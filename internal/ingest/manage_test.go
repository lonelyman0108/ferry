package ingest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/probe"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

func zeroWindow(d source.Doc) source.Doc {
	z := 0
	d.MergeWindow = &z
	return d
}

func versionOf(t *testing.T, e *env, value string) store.Version {
	t.Helper()
	var vs []store.Version
	e.svc.DB.Order("id").Find(&vs)
	for _, v := range vs {
		if got, _ := e.svc.Reveal(v); got == value {
			return v
		}
	}
	t.Fatalf("找不到值 %q 的版本", value)
	return store.Version{}
}

func TestReview(t *testing.T) {
	d := zeroWindow(ninebot(t))
	d.Review = source.ReviewManual
	e := newEnv(t, d)
	ctx := context.Background()
	e.sync("ninebot", map[string]string{"device_id": "DEV-001"})
	e.sync("ninebot", map[string]string{"device_id": "DEV-002"})
	first, second := versionOf(t, e, "DEV-001"), versionOf(t, e, "DEV-002")

	if err := e.svc.Approve(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if cur := e.current(DefaultIdentity); cur["device_id"] != "DEV-001" {
		t.Errorf("通过后应成为当前值：%v", cur)
	}
	if last := e.evs[len(e.evs)-1]; last.Type != events.ValueUpdated || last.Cause != events.CauseApprove {
		t.Errorf("事件 = %+v", last)
	}
	if err := e.svc.Reject(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	var st *StateError
	if err := e.svc.Approve(ctx, second.ID); !errors.As(err, &st) {
		t.Errorf("已驳回的版本不能再通过：%v", err)
	}
	if err := e.svc.Approve(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("不存在的版本：%v", err)
	}
}

func TestActivateRollback(t *testing.T) {
	e := newEnv(t, zeroWindow(ninebot(t)))
	ctx := context.Background()
	e.sync("ninebot", map[string]string{"device_id": "DEV-001"})
	e.sync("ninebot", map[string]string{"device_id": "DEV-002"})
	old := versionOf(t, e, "DEV-001")
	var st *StateError
	if err := e.svc.Activate(ctx, versionOf(t, e, "DEV-002").ID); !errors.As(err, &st) {
		t.Errorf("已经是当前值时应报错：%v", err)
	}
	if err := e.svc.Activate(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	if cur := e.current(DefaultIdentity); cur["device_id"] != "DEV-001" {
		t.Errorf("回滚后当前值 = %v", cur)
	}
	if last := e.evs[len(e.evs)-1]; last.Type != events.ValueUpdated || last.Cause != events.CauseActivate {
		t.Errorf("回滚应发出更新事件（目的地据此重新推送）：%+v", last)
	}
	e.sync("ninebot", map[string]string{"device_id": "x"})
	if err := e.svc.Activate(ctx, versionOf(t, e, "x").ID); !errors.As(err, &st) {
		t.Errorf("驳回的版本不能设为当前值：%v", err)
	}
}

func TestCleanup(t *testing.T) {
	e := newEnv(t, zeroWindow(ninebot(t)))
	start := e.now
	// 70 个版本，每天一个：前 70 天的都比 180 天的截止线早。
	for i := 0; i < 70; i++ {
		e.now = start.Add(time.Duration(i) * 24 * time.Hour)
		e.sync("ninebot", map[string]string{"device_id": fmt.Sprintf("DEV-%03d", i)})
	}
	e.now = start.Add(400 * 24 * time.Hour)
	n, err := e.svc.Cleanup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var left int64
	e.svc.DB.Model(&store.Version{}).Count(&left)
	if n != 20 || left != KeepVersions {
		t.Errorf("删除 %d 个、剩 %d 个；期望删 20、剩 %d", n, left, KeepVersions)
	}
	if cur := e.current(DefaultIdentity); cur["device_id"] != "DEV-069" {
		t.Errorf("当前值不能被清理：%v", cur)
	}
	var oldest store.Version
	e.svc.DB.Order("id").First(&oldest)
	if v, _ := e.svc.Reveal(oldest); v != "DEV-020" {
		t.Errorf("应删掉最旧的那些，最旧的剩下 %q", v)
	}

	e2 := newEnv(t, zeroWindow(ninebot(t)))
	for i := 0; i < 60; i++ {
		e2.now = e2.now.Add(time.Hour)
		e2.sync("ninebot", map[string]string{"device_id": fmt.Sprintf("DEV-%03d", i)})
	}
	if n, _ := e2.svc.Cleanup(context.Background()); n != 0 {
		t.Errorf("180 天内的版本都要保留，却删了 %d 个", n)
	}
}

func TestCleanupOrphans(t *testing.T) {
	jd := zeroWindow(source.Doc{
		Key: "jd", Name: "京东", IdentityField: "pt_pin",
		Matchers: []source.MatcherDoc{{Name: "api", Host: "*.jd.com"}},
		Fields: []source.FieldDoc{
			{Key: "pt_key", In: "cookie", Path: "pt_key"},
			{Key: "pt_pin", In: "cookie", Path: "pt_pin"},
		},
	})
	e := newEnv(t, zeroWindow(ninebot(t)), jd)
	e.sync("ninebot", map[string]string{"authorization": jwtToken(e.now.Add(time.Hour)), "device_id": "DEV-001"})
	e.sync("jd", map[string]string{"pt_key": "AAJ-1", "pt_pin": "jd_alice"})
	ctx := context.Background()
	db := e.svc.DB

	var jdSrc, nbSrc store.Source
	db.Where(map[string]any{"key": "jd"}).First(&jdSrc)
	db.Where(map[string]any{"key": "ninebot"}).First(&nbSrc)
	b := store.Binding{SourceID: jdSrc.ID, DestinationID: 1, Mode: store.ModeJoined, Rename: "{}", Enabled: true}
	if err := db.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{store.PushQueued, store.PushSuccess} {
		if err := db.Create(&store.PushJob{BindingID: b.ID, Status: st, NextAttemptAt: e.now, Trigger: "manual"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 直接删来源这一行，不走 source.Delete：身份、版本这些表没有外键，会留下来。
	if err := db.Delete(&store.Source{}, jdSrc.ID).Error; err != nil {
		t.Fatal(err)
	}
	// 直接删九号的 device_id 字段这一行，不走 source.Update，用来验证兜底清理能清掉孤立字段版本。
	nb, err := source.Load(ctx, db, nbSrc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&store.Field{}, nb.Fields[1].ID).Error; err != nil {
		t.Fatal(err)
	}

	n, err := e.svc.Cleanup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("删除 %d 个版本，期望 3 个（京东两个、九号 device_id 一个）", n)
	}
	count := func(m any, where ...any) int64 {
		var c int64
		q := db.Model(m)
		if len(where) > 0 {
			q = q.Where(where[0], where[1:]...)
		}
		q.Count(&c)
		return c
	}
	if v, i := count(&store.Version{}), count(&store.Identity{}); v != 1 || i != 1 {
		t.Errorf("剩 %d 个版本、%d 个身份，期望九号的 authorization 和默认身份各 1 个", v, i)
	}
	if c := count(&store.Batch{}, "source_id = ?", jdSrc.ID); c != 0 {
		t.Errorf("已删来源的批次还剩 %d 个", c)
	}
	if c := count(&store.Binding{}); c != 0 {
		t.Errorf("已删来源的映射还剩 %d 个", c)
	}
	if q, s := count(&store.PushJob{}, "status = ?", store.PushQueued), count(&store.PushJob{}, "status = ?", store.PushSuccess); q != 0 || s != 1 {
		t.Errorf("排队中的任务剩 %d 个（期望 0），推送记录剩 %d 个（期望 1）", q, s)
	}
}

func TestCheckExpiring(t *testing.T) {
	d := zeroWindow(ninebot(t))
	d.Fields[0].MinLen = 0
	e := newEnv(t, d)
	e.sync("ninebot", map[string]string{"authorization": jwtToken(e.now.Add(ExpiringHorizon + 24*time.Hour))})
	if n, _ := e.svc.CheckExpiring(context.Background()); n != 0 {
		t.Errorf("超出即将过期窗口不应提醒：%d", n)
	}
	e.now = e.now.Add(25 * time.Hour)
	if n, _ := e.svc.CheckExpiring(context.Background()); n != 1 {
		t.Fatalf("进入 3 天即将过期窗口内应提醒 1 次：%d", n)
	}
	last := e.evs[len(e.evs)-1]
	if last.Type != events.ValueExpiring || last.ExpiresAt == nil || last.Fields[0] != "authorization" {
		t.Errorf("事件 = %+v", last)
	}
	if n, _ := e.svc.CheckExpiring(context.Background()); n != 0 {
		t.Errorf("同一个版本只提醒一次：%d", n)
	}
}

func TestCleanupChunkedOver500(t *testing.T) {
	e := newEnv(t, zeroWindow(ninebot(t)))
	e.sync("ninebot", map[string]string{"device_id": "DEV-CURRENT"})
	var ident store.Identity
	e.svc.DB.First(&ident)
	var field store.Field
	e.svc.DB.Where(map[string]any{"key": "device_id"}).First(&field)
	var batch store.Batch
	e.svc.DB.First(&batch)

	oldAt := e.now.AddDate(0, 0, -(KeepDays + 30))
	const extraOld = 600
	rows := make([]store.Version, extraOld)
	for i := 0; i < extraOld; i++ {
		rows[i] = store.Version{
			BatchID: batch.ID, SourceID: ident.SourceID, FieldID: field.ID, IdentityID: &ident.ID,
			Value: fmt.Sprintf("OLD-%04d", i), ValueHash: fmt.Sprintf("h-%04d", i),
			Status: store.VersionValid, SeenCount: 1, LastSeenAt: oldAt, CreatedAt: oldAt,
		}
	}
	if err := e.svc.DB.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}

	deleted, err := e.svc.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("分批清理超 500 条版本失败：%v", err)
	}
	// 原有 1 条当前值 + 600 条旧值 = 601 条；保留 KeepVersions(50) 条，删掉 551 条。
	wantDeleted := extraOld + 1 - KeepVersions
	if deleted != wantDeleted {
		t.Errorf("删除 %d 条，期望 %d 条", deleted, wantDeleted)
	}
	var left int64
	e.svc.DB.Model(&store.Version{}).Count(&left)
	if left != KeepVersions {
		t.Errorf("剩余 %d 条，期望 %d 条", left, KeepVersions)
	}
}

func TestProbeIdentityAndPeriodicProbes(t *testing.T) {
	var mode atomic.Int32 // 0=valid, 1=invalid, 2=error
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte(`{"code":0}`))
		case 1:
			_, _ = w.Write([]byte(`{"code":401}`))
		default:
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	d := zeroWindow(source.Doc{
		Key: "checksvc", Name: "定时检测源", ProbeIntervalHours: 6,
		Matchers: []source.MatcherDoc{{Name: "api", Host: "api.check.example.com"}},
		Fields:   []source.FieldDoc{{Key: "token", In: "header", Path: "Authorization", Sensitive: true}},
		Probe: &probe.Spec{
			URL:     ts.URL + "/me",
			Headers: map[string]string{"Authorization": "{{.token}}"},
			Expect:  "status == 200 && json.code == 0",
			Timeout: 2,
		},
	})
	noProbe := zeroWindow(ninebot(t))
	e := newEnv(t, d, noProbe)
	ctx := context.Background()

	e.sync("checksvc", map[string]string{"token": "tok-ok"})
	e.process()
	var ident store.Identity
	e.svc.DB.First(&ident)

	// 手动探测有效。
	out, err := e.svc.ProbeIdentity(ctx, ident.ID)
	if err != nil || out.Status != store.ProbeStatusValid {
		t.Fatalf("有效探测 = %+v, err=%v", out, err)
	}

	// 刚检测过，定期检测不应立即重复跑。
	if n, err := e.svc.CheckPeriodicProbes(ctx); err != nil || n != 0 {
		t.Errorf("未到间隔的定期检测 = %d, err=%v，期望 0", n, err)
	}

	// 推进 6 小时且令远端返回失效：定期检测应执行、落库 invalid 并发出一次 EventValueInvalid。
	e.now = e.now.Add(6 * time.Hour)
	mode.Store(1)
	if n, err := e.svc.CheckPeriodicProbes(ctx); err != nil || n != 1 {
		t.Fatalf("到期定期检测 = %d, err=%v，期望 1", n, err)
	}
	var got store.Identity
	e.svc.DB.First(&got, ident.ID)
	if got.ProbeStatus != store.ProbeStatusInvalid || got.ProbeCheckedAt == nil || !got.ProbeCheckedAt.Equal(e.now) {
		t.Errorf("失效后身份探测状态不对：%+v", got)
	}
	invalidEvents := 0
	for _, ev := range e.evs {
		if ev.Type == events.EventValueInvalid {
			invalidEvents++
		}
	}
	if invalidEvents != 1 {
		t.Fatalf("首次检测失效后应发出 1 次 value.invalid 事件，实际 %d", invalidEvents)
	}

	// 再推进 6 小时仍失效：定期检测更新检测时间但不重复刷通知。
	e.now = e.now.Add(6 * time.Hour)
	if n, err := e.svc.CheckPeriodicProbes(ctx); err != nil || n != 1 {
		t.Fatalf("第二次到期定期检测 = %d, err=%v", n, err)
	}
	invalidEvents = 0
	for _, ev := range e.evs {
		if ev.Type == events.EventValueInvalid {
			invalidEvents++
		}
	}
	if invalidEvents != 1 {
		t.Errorf("持续失效时定期检测不应重复发 value.invalid，实际 %d", invalidEvents)
	}

	// 手动 ProbeIdentity 仍会明确记录错误态。
	mode.Store(2)
	errOut, err := e.svc.ProbeIdentity(ctx, ident.ID)
	if err != nil || errOut.Status != store.ProbeStatusError {
		t.Errorf("探测出错态 = %+v, err=%v", errOut, err)
	}

	// 未配置 Probe 的来源返回 StateError；不存在的身份返回 ErrNotFound。
	e.sync("ninebot", map[string]string{"device_id": "DEV-001"})
	var nbIdent store.Identity
	e.svc.DB.Where("id <> ?", ident.ID).First(&nbIdent)
	var stErr *StateError
	if _, err := e.svc.ProbeIdentity(ctx, nbIdent.ID); !errors.As(err, &stErr) {
		t.Errorf("无探测配置的来源应返回 StateError，得到 %v", err)
	}
	if _, err := e.svc.ProbeIdentity(ctx, 99999); !errors.Is(err, ErrNotFound) {
		t.Errorf("不存在的身份应返回 ErrNotFound，得到 %v", err)
	}
}

func TestDeleteIdentity(t *testing.T) {
	e := newEnv(t, zeroWindow(ninebot(t)))
	ctx := context.Background()
	e.sync("ninebot", map[string]string{"device_id": "DEV-001"})
	var ident store.Identity
	e.svc.DB.First(&ident)

	// 为该身份造排队中、运行中、以及已完成的推送任务。
	for _, st := range []string{store.PushQueued, store.PushRunning, store.PushSuccess} {
		if err := e.svc.DB.Create(&store.PushJob{
			BindingID: 1, IdentityID: &ident.ID, Status: st, NextAttemptAt: e.now, Trigger: "manual",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := e.svc.DeleteIdentity(ctx, ident.ID); err != nil {
		t.Fatalf("DeleteIdentity 失败：%v", err)
	}
	var idents, versions, activeJobs, doneJobs int64
	e.svc.DB.Model(&store.Identity{}).Count(&idents)
	e.svc.DB.Model(&store.Version{}).Count(&versions)
	e.svc.DB.Model(&store.PushJob{}).Where("status IN ?", []string{store.PushQueued, store.PushRunning}).Count(&activeJobs)
	e.svc.DB.Model(&store.PushJob{}).Where("status = ?", store.PushSuccess).Count(&doneJobs)
	if idents != 0 || versions != 0 || activeJobs != 0 || doneJobs != 1 {
		t.Errorf("删除身份后计数不对：idents=%d versions=%d activeJobs=%d doneJobs=%d", idents, versions, activeJobs, doneJobs)
	}
	if err := e.svc.DeleteIdentity(ctx, ident.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("删除不存在的身份应返回 ErrNotFound，得到 %v", err)
	}
}
