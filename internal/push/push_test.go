package push

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/dest"
	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/ingest"
	"github.com/lonelyman0108/ferry/internal/secret"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

type fakeAdapter struct {
	pushes []dest.Push
	fail   error
}

func (f *fakeAdapter) Upsert(_ context.Context, p dest.Push) error {
	if f.fail != nil {
		return f.fail
	}
	f.pushes = append(f.pushes, p)
	return nil
}

func (f *fakeAdapter) Test(context.Context) error { return nil }

type env struct {
	t       *testing.T
	db      *store.Store
	ing     *ingest.Service
	push    *Service
	adapter *fakeAdapter
	sub     store.Subscription
	now     time.Time
	evs     []events.Event
}

func newEnv(t *testing.T, d source.Doc) *env {
	t.Helper()
	st, err := store.Open(config.Database{Driver: config.DriverSQLite, DSN: filepath.Join(t.TempDir(), "f.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	key, _ := secret.GenerateKey()
	box, _ := secret.New(key)
	e := &env{t: t, db: st, now: time.Unix(1_800_000_000, 0), adapter: &fakeAdapter{}}
	bus := &events.Bus{}
	clock := func() time.Time { return e.now }
	e.ing = &ingest.Service{DB: st.DB, Box: box, Bus: bus, Now: clock}
	e.push = &Service{DB: st.DB, Box: box, Bus: bus, Now: clock, Adapter: func(store.Destination) (dest.Adapter, error) { return e.adapter, nil }}
	bus.Subscribe(e.push.OnEvent)
	bus.Subscribe(func(ev events.Event) { e.evs = append(e.evs, ev) })
	zero := 0
	d.MergeWindow = &zero
	d.Normalize()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Create(context.Background(), st.DB, d); err != nil {
		t.Fatal(err)
	}
	e.sub = store.Subscription{Name: "p", Client: "surge", EndpointID: 1, TokenHash: "h", TokenPrefix: "p", TokenSealed: "s", AllSources: true, SourceKeys: "[]"}
	st.DB.Create(&e.sub)
	return e
}

func (e *env) bind(mode, rename string) store.Binding {
	d := store.Destination{Name: "ql-" + mode, Kind: dest.KindQinglong, Config: "x", Enabled: true}
	e.db.DB.Create(&d)
	b := store.Binding{SourceID: 1, DestinationID: d.ID, Mode: mode, Rename: rename, Enabled: true}
	if err := e.db.DB.Create(&b).Error; err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) sync(fields map[string]string) {
	e.t.Helper()
	if _, err := e.ing.Sync(context.Background(), e.sub, ingest.SyncInput{Source: e.srcKey(), Fields: fields}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) srcKey() string {
	var s store.Source
	e.db.DB.First(&s)
	return s.Key
}

func (e *env) run() int {
	e.t.Helper()
	n, err := e.push.ProcessDue(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func ninebot(t *testing.T) source.Doc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "source", "testdata", "ninebot.json"))
	if err != nil {
		t.Fatal(err)
	}
	env, err := source.UnmarshalEnvelope(data)
	if err != nil {
		t.Fatal(err)
	}
	d := env.Source
	d.Probe = nil
	d.Fields[0].Type, d.Fields[0].MinLen = "text", 0
	return d
}

func TestPerIdentityWithRename(t *testing.T) {
	e := newEnv(t, ninebot(t))
	e.bind(store.ModePerIdentity, `{"NINEBOT_AUTHORIZATION":"TEMP_NINEBOT_AUTHORIZATION","NINEBOT_DEVICE_ID":"TEMP_NINEBOT_DEVICE_ID"}`)

	e.sync(map[string]string{"authorization": "tok-1", "device_id": "DEV-1"})
	var queued int64
	e.db.DB.Model(&store.PushJob{}).Where("status = ?", store.PushQueued).Count(&queued)
	if queued != 1 {
		t.Fatalf("值更新后应排 1 个任务，实际 %d", queued)
	}
	e.sync(map[string]string{"authorization": "tok-2"})
	e.db.DB.Model(&store.PushJob{}).Where("status = ?", store.PushQueued).Count(&queued)
	if queued != 1 {
		t.Errorf("排队中的任务应合并，实际 %d", queued)
	}
	if e.run() != 1 {
		t.Fatal("应执行 1 个任务")
	}
	p := e.adapter.pushes[0]
	want := map[string]string{"TEMP_NINEBOT_AUTHORIZATION": "tok-2", "TEMP_NINEBOT_DEVICE_ID": "DEV-1"}
	if len(p.Vars) != 2 {
		t.Fatalf("变量 = %+v", p.Vars)
	}
	for _, v := range p.Vars {
		if want[v.Name] != v.Value || v.Remarks != "ferry:ninebot:default" {
			t.Errorf("变量 %+v 不对（执行时应读最新值）", v)
		}
	}
	var job store.PushJob
	e.db.DB.First(&job)
	if job.Status != store.PushSuccess || job.Detail != "TEMP_NINEBOT_AUTHORIZATION,TEMP_NINEBOT_DEVICE_ID" {
		t.Errorf("任务 = %+v", job)
	}
}

func TestTriggerFollowsCause(t *testing.T) {
	e := newEnv(t, ninebot(t))
	e.bind(store.ModePerIdentity, "{}")
	e.sync(map[string]string{"authorization": "tok-1", "device_id": "DEV-1"})
	e.run()
	e.sync(map[string]string{"authorization": "tok-2"})
	e.run()
	var vs []store.Version
	e.db.DB.Order("id").Find(&vs)
	var first store.Version
	for _, v := range vs {
		if got, _ := e.ing.Reveal(v); got == "tok-1" {
			first = v
		}
	}
	if err := e.ing.Activate(context.Background(), first.ID); err != nil {
		t.Fatal(err)
	}
	var jobs []store.PushJob
	e.db.DB.Order("id").Find(&jobs)
	got := make([]string, 0, len(jobs))
	for _, j := range jobs {
		got = append(got, j.Trigger)
	}
	if strings.Join(got, ",") != "value.updated,value.updated,activate" {
		t.Errorf("触发原因 = %v，期望回传生效记 value.updated、恢复旧值记 activate", got)
	}
}

func jdDoc() source.Doc {
	return source.Doc{
		Key: "jd", Name: "京东", IdentityField: "pt_pin",
		Matchers: []source.MatcherDoc{{Name: "api", Host: "*.jd.com"}},
		Fields: []source.FieldDoc{
			{Key: "pt_key", In: "cookie", Path: "pt_key", Sensitive: true},
			{Key: "pt_pin", In: "cookie", Path: "pt_pin"},
			{Key: "extra", In: "cookie", Path: "extra"},
		},
		Outputs: []source.OutputDoc{
			{Name: "JD_COOKIE", Template: "pt_key={{.pt_key}};pt_pin={{.pt_pin}};"},
			{Name: "JD_EXTRA", Template: "{{.extra}}"},
		},
	}
}

func TestJoinedSkipsIncompleteIdentities(t *testing.T) {
	e := newEnv(t, jdDoc())
	e.bind(store.ModeJoined, "{}")
	e.sync(map[string]string{"pt_key": "K1", "pt_pin": "alice", "extra": "E1"})
	e.sync(map[string]string{"pt_key": "K2", "pt_pin": "bob"})
	e.sync(map[string]string{"pt_key": "K3", "pt_pin": "carol", "extra": "E3"})
	e.run()
	last := e.adapter.pushes[len(e.adapter.pushes)-1]
	got := map[string]string{}
	for _, v := range last.Vars {
		got[v.Name] = v.Value
		if v.Remarks != "ferry:jd" {
			t.Errorf("合成一条时备注 = %q", v.Remarks)
		}
	}
	if got["JD_COOKIE"] != "pt_key=K1;pt_pin=alice;&pt_key=K3;pt_pin=carol;" || got["JD_EXTRA"] != "E1&E3" {
		t.Errorf("缺 extra 的 bob 应整个跳过，两个变量按身份对齐：%v", got)
	}
}

func TestRetryThenFail(t *testing.T) {
	e := newEnv(t, ninebot(t))
	e.bind(store.ModePerIdentity, "{}")
	e.adapter.fail = errors.New("连接青龙失败")
	e.sync(map[string]string{"device_id": "DEV-1"})
	for i := 1; i <= MaxAttempts; i++ {
		if e.run() != 1 {
			t.Fatalf("第 %d 次应执行", i)
		}
		var job store.PushJob
		e.db.DB.First(&job)
		if i < MaxAttempts {
			wait := RetryBase << (i - 1)
			if job.Status != store.PushQueued || job.Attempts != i || !job.NextAttemptAt.Equal(e.now.Add(wait)) {
				t.Fatalf("第 %d 次失败后 = %+v，期望等 %v", i, job, wait)
			}
			if e.run() != 0 {
				t.Fatal("没到重试时间不应执行")
			}
			e.now = e.now.Add(wait)
		} else if job.Status != store.PushFailed {
			t.Fatalf("试满 %d 次应失败：%+v", MaxAttempts, job)
		}
	}
	last := e.evs[len(e.evs)-1]
	if last.Type != events.PushFailed || last.SourceKey != "ninebot" {
		t.Errorf("应发出推送失败事件：%+v", last)
	}
}

func TestSkipAndStuck(t *testing.T) {
	e := newEnv(t, ninebot(t))
	b := e.bind(store.ModePerIdentity, "{}")
	e.sync(map[string]string{"device_id": "DEV-1"})
	e.db.DB.Model(&store.Destination{}).Where("id = ?", b.DestinationID).Update("enabled", false)
	e.run()
	var job store.PushJob
	e.db.DB.Last(&job)
	if job.Status != store.PushSkipped || len(e.adapter.pushes) != 0 {
		t.Errorf("目的地停用时应跳过：%+v", job)
	}

	ident := uint(1)
	stuck := store.PushJob{BindingID: b.ID, IdentityID: &ident, Status: store.PushRunning, NextAttemptAt: e.now.Add(-time.Hour), Trigger: "manual"}
	e.db.DB.Create(&stuck)
	e.db.DB.Model(&store.Destination{}).Where("id = ?", b.DestinationID).Update("enabled", true)
	if e.run() != 1 {
		t.Error("卡在运行中的任务应重新排队并执行")
	}

	// 来源没有输出变量：跳过，原因写清楚。
	e.db.DB.Where("source_id = ?", b.SourceID).Delete(&store.Output{})
	e.sync(map[string]string{"device_id": "DEV-2"})
	e.run()
	var last store.PushJob
	e.db.DB.Last(&last)
	if last.Status != store.PushSkipped || last.LastError != "来源未配置输出变量" {
		t.Errorf("来源没有输出变量时应跳过并说明：%+v", last)
	}
}

type blockingAdapter struct {
	onUpsert func(ctx context.Context, p dest.Push) error
}

func (b *blockingAdapter) Upsert(ctx context.Context, p dest.Push) error { return b.onUpsert(ctx, p) }
func (b *blockingAdapter) Test(context.Context) error                    { return nil }

func TestBindingMutexSerializesConcurrentPushes(t *testing.T) {
	e := newEnv(t, ninebot(t))
	b := e.bind(store.ModePerIdentity, "{}")
	e.sync(map[string]string{"device_id": "DEV-1"})

	var active atomic.Int32
	var maxConcurrent atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32

	e.push.Adapter = func(store.Destination) (dest.Adapter, error) {
		return &blockingAdapter{onUpsert: func(_ context.Context, _ dest.Push) error {
			cur := active.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer active.Add(-1)
			if calls.Add(1) == 1 {
				entered <- struct{}{}
				<-release
			}
			return nil
		}}, nil
	}

	var firstJob store.PushJob
	e.db.DB.First(&firstJob)
	ident := uint(1)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := e.push.Run(context.Background(), firstJob.ID); err != nil {
			t.Errorf("Worker Run 失败：%v", err)
		}
	}()

	<-entered

	// Worker 持有该 binding_id 的互斥锁期间发起手动推送，必须排队等待而不能并发进入 Upsert。
	manualDone := make(chan store.PushJob, 1)
	go func() {
		job, err := e.push.PushNow(context.Background(), b, &ident, "manual")
		if err != nil {
			t.Errorf("PushNow 失败：%v", err)
		}
		manualDone <- job
	}()

	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("同一 binding_id 并发推送未互斥：已进入 Upsert %d 次", calls.Load())
	}

	close(release)
	wg.Wait()
	manualJob := <-manualDone
	if manualJob.Status != store.PushSuccess {
		t.Errorf("手动推送最终状态 = %+v，期望 success", manualJob)
	}
	if maxConcurrent.Load() != 1 {
		t.Errorf("同一 binding_id 最大并发数 = %d，期望 1", maxConcurrent.Load())
	}
}

func TestProcessDueRunsDifferentDestinationsConcurrently(t *testing.T) {
	e := newEnv(t, ninebot(t))
	dSlow := store.Destination{Name: "slow-dest", Kind: dest.KindQinglong, Config: "x", Enabled: true}
	dFast := store.Destination{Name: "fast-dest", Kind: dest.KindWebhook, Config: "x", Enabled: true}
	e.db.DB.Create(&dSlow)
	e.db.DB.Create(&dFast)
	e.db.DB.Create(&store.Binding{SourceID: 1, DestinationID: dSlow.ID, Mode: store.ModePerIdentity, Rename: "{}", Enabled: true})
	e.db.DB.Create(&store.Binding{SourceID: 1, DestinationID: dFast.ID, Mode: store.ModePerIdentity, Rename: "{}", Enabled: true})

	slowEntered := make(chan struct{})
	releaseSlow := make(chan struct{})
	fastDone := make(chan struct{})

	e.push.Adapter = func(d store.Destination) (dest.Adapter, error) {
		if d.ID == dSlow.ID {
			return &blockingAdapter{onUpsert: func(_ context.Context, _ dest.Push) error {
				close(slowEntered)
				<-releaseSlow
				return nil
			}}, nil
		}
		return &blockingAdapter{onUpsert: func(_ context.Context, _ dest.Push) error {
			close(fastDone)
			return nil
		}}, nil
	}

	e.sync(map[string]string{"device_id": "DEV-1"})

	done := make(chan int, 1)
	go func() {
		n, err := e.push.ProcessDue(context.Background())
		if err != nil {
			t.Errorf("ProcessDue 失败：%v", err)
		}
		done <- n
	}()

	select {
	case <-slowEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("等待慢目的地进入 Upsert 超时")
	}
	// 慢目的地阻塞期间，快目的地必须不受阻塞地完成。
	select {
	case <-fastDone:
	case <-time.After(3 * time.Second):
		t.Fatal("快目的地被慢目的地阻塞")
	}
	close(releaseSlow)
	if n := <-done; n != 2 {
		t.Errorf("执行任务数 = %d，期望 2", n)
	}
}

func TestEnqueueResetsRetryAndWakes(t *testing.T) {
	e := newEnv(t, ninebot(t))
	b := e.bind(store.ModePerIdentity, "{}")
	e.adapter.fail = errors.New("临时网络错误")
	wake := e.push.Wake()

	e.sync(map[string]string{"device_id": "DEV-1"})
	select {
	case <-wake:
	default:
		t.Fatal("首次入队应触发 Wake 通道")
	}

	// 失败两次后进入退避等待。
	e.run()
	e.now = e.now.Add(RetryBase)
	e.run()

	var job store.PushJob
	e.db.DB.First(&job)
	if job.Status != store.PushQueued || job.Attempts != 2 || !job.NextAttemptAt.After(e.now) {
		t.Fatalf("两次失败后状态不对：%+v", job)
	}

	// 复用已有排队任务时，应重置 Attempts = 0、NextAttemptAt = now 并再次唤醒。
	ident := uint(1)
	reused, err := e.push.Enqueue(context.Background(), b, &ident, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if reused.ID != job.ID || reused.Attempts != 0 || !reused.NextAttemptAt.Equal(e.now) {
		t.Errorf("复用排队任务未重置计数或执行时间：%+v", reused)
	}
	select {
	case <-wake:
	default:
		t.Error("复用排队任务时也应触发 Wake 通道")
	}
}

func TestPermanentMissingConfigFailsImmediately(t *testing.T) {
	e := newEnv(t, ninebot(t))
	b := e.bind(store.ModePerIdentity, "{}")
	e.sync(map[string]string{"device_id": "DEV-1"})

	// 删除目的地后执行任务，应一次直接标为 failed，不再重试 5 次。
	if err := e.db.DB.Delete(&store.Destination{}, b.DestinationID).Error; err != nil {
		t.Fatal(err)
	}
	if n := e.run(); n != 1 {
		t.Fatalf("执行数 = %d，期望 1", n)
	}
	var job store.PushJob
	e.db.DB.First(&job)
	if job.Status != store.PushFailed || job.Attempts != 1 || !strings.Contains(job.LastError, "目的地不存在") {
		t.Errorf("目的地已删除时应立即失败不重试：%+v", job)
	}
}

func TestRenderErrorIsRecorded(t *testing.T) {
	d := ninebot(t)
	d.Fields[1].MaxLen = 0
	e := newEnv(t, d)
	e.bind(store.ModePerIdentity, "{}")
	// 只保留依赖 authorization 的输出变量，而只回传 device_id，验证记录真实模板渲染错误。
	e.db.DB.Where("name = ?", "NINEBOT_DEVICE_ID").Delete(&store.Output{})
	e.sync(map[string]string{"device_id": "DEV-1"})
	e.run()
	var skipped store.PushJob
	e.db.DB.Last(&skipped)
	if skipped.Status != store.PushSkipped || !strings.Contains(skipped.LastError, "map has no entry for key") {
		t.Errorf("缺字段跳过应记录真实模板渲染错误：%+v", skipped)
	}

	// 输出模板渲染结果超过 64KB 上限时，应返回真实渲染错误而非吞掉为跳过。
	bigVal := strings.Repeat("A", 10000)
	e.db.DB.Model(&store.Output{}).Where("name = ?", "NINEBOT_AUTHORIZATION").
		Update("template", strings.Repeat("{{.device_id}}", 7))
	e.sync(map[string]string{"device_id": bigVal})
	e.run()
	var failedRender store.PushJob
	e.db.DB.Last(&failedRender)
	if failedRender.Status == store.PushSkipped || !strings.Contains(failedRender.LastError, "渲染结果超过") {
		t.Errorf("模板渲染超长应记录真实渲染错误：%+v", failedRender)
	}
}

func TestCleanupPushJobs(t *testing.T) {
	e := newEnv(t, ninebot(t))
	b := e.bind(store.ModePerIdentity, "{}")
	oldTime := e.now.AddDate(0, 0, -100)
	recentTime := e.now.AddDate(0, 0, -10)

	// 插入 10 条超期终态记录、1 条近期终态记录、以及排队中和运行中各 1 条。
	for i := 0; i < 10; i++ {
		st := store.PushSuccess
		if i%3 == 1 {
			st = store.PushFailed
		} else if i%3 == 2 {
			st = store.PushSkipped
		}
		ts := oldTime.Add(time.Duration(i) * time.Minute)
		e.db.DB.Create(&store.PushJob{BindingID: b.ID, Status: st, NextAttemptAt: ts, Trigger: "auto", CreatedAt: ts})
	}
	e.db.DB.Create(&store.PushJob{BindingID: b.ID, Status: store.PushSuccess, NextAttemptAt: recentTime, Trigger: "auto", CreatedAt: recentTime})
	e.db.DB.Create(&store.PushJob{BindingID: b.ID, Status: store.PushQueued, NextAttemptAt: oldTime, Trigger: "auto", CreatedAt: oldTime})
	e.db.DB.Create(&store.PushJob{BindingID: b.ID, Status: store.PushRunning, NextAttemptAt: oldTime, Trigger: "auto", CreatedAt: oldTime})

	// 保留 90 天内且每个绑定至少留 3 条终态：近期有 1 条，故超期终态应留 2 条、删 8 条；排队/运行中不动。
	if err := e.push.Cleanup(context.Background(), 90, 3); err != nil {
		t.Fatalf("Cleanup 失败：%v", err)
	}
	var terminalCount, activeCount int64
	e.db.DB.Model(&store.PushJob{}).Where("status IN ?", []string{store.PushSuccess, store.PushFailed, store.PushSkipped}).Count(&terminalCount)
	e.db.DB.Model(&store.PushJob{}).Where("status IN ?", []string{store.PushQueued, store.PushRunning}).Count(&activeCount)
	if terminalCount != 3 || activeCount != 2 {
		t.Errorf("Cleanup 后终态=%d（期望 3），活跃=%d（期望 2）", terminalCount, activeCount)
	}
}
