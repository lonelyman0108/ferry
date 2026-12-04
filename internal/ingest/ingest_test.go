package ingest

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/probe"
	"github.com/lonelyman0108/ferry/internal/rules"
	"github.com/lonelyman0108/ferry/internal/secret"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

type env struct {
	t   *testing.T
	svc *Service
	sub store.Subscription
	now time.Time
	evs []events.Event
}

func newEnv(t *testing.T, docs ...source.Doc) *env {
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
	e := &env{t: t, now: time.Unix(1_800_000_000, 0)}
	bus := &events.Bus{}
	bus.Subscribe(func(ev events.Event) { e.evs = append(e.evs, ev) })
	e.svc = &Service{DB: st.DB, Box: box, Bus: bus, Now: func() time.Time { return e.now }}
	for _, d := range docs {
		d.Normalize()
		if err := d.Validate(); err != nil {
			t.Fatal(err)
		}
		if _, err := source.Create(context.Background(), st.DB, d); err != nil {
			t.Fatal(err)
		}
	}
	e.sub = store.Subscription{Name: "iPhone", Client: "surge", EndpointID: 1, TokenHash: "h", TokenPrefix: "p", TokenSealed: "s", AllSources: true, SourceKeys: "[]"}
	if err := st.DB.Create(&e.sub).Error; err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) sync(src string, fields map[string]string) SyncResult {
	e.t.Helper()
	r, err := e.svc.Sync(context.Background(), e.sub, SyncInput{Source: src, Fields: fields})
	if err != nil {
		e.t.Fatalf("Sync：%v", err)
	}
	return r
}

func (e *env) process() int {
	e.t.Helper()
	n, err := e.svc.ProcessDue(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// current 返回某来源某身份下各字段的当前值（明文）。
func (e *env) current(identityKey string) map[string]string {
	var ident store.Identity
	if err := e.svc.DB.Where(map[string]any{"key": identityKey}).First(&ident).Error; err != nil {
		return nil
	}
	var vs []store.Version
	e.svc.DB.Where("identity_id = ? AND current = ?", ident.ID, true).Find(&vs)
	out := map[string]string{}
	for _, v := range vs {
		var f store.Field
		e.svc.DB.First(&f, v.FieldID)
		val, err := e.svc.Reveal(v)
		if err != nil {
			e.t.Fatal(err)
		}
		out[f.Key] = val
	}
	return out
}

func jwtToken(exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"HS256"}`)) + "." + enc([]byte(`{"exp":`+strconv.FormatInt(exp.Unix(), 10)+`}`)) + ".c2lnbmF0dXJl"
}

// ninebot 返回去掉了主动探测的九号示例：单元测试不访问外网，探测另有专门的用例。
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
	return d
}

func TestMergeWindowAndDedupe(t *testing.T) {
	e := newEnv(t, ninebot(t))
	tok := jwtToken(e.now.Add(48 * time.Hour))

	if r := e.sync("ninebot", map[string]string{"authorization": tok}); r.Result != ResultAccepted || !strings.Contains(r.Message, "1 分钟") {
		t.Fatalf("第一次回传 = %+v", r)
	}
	if e.process() != 0 {
		t.Error("窗口未到期、字段未到齐时不应处理")
	}
	e.now = e.now.Add(30 * time.Second)
	// 第二次回传后两个字段都到齐了，不等窗口结束就处理。
	if r := e.sync("ninebot", map[string]string{"device_id": "DEV-001", "authorization": tok}); r.Result != ResultAccepted || strings.Contains(r.Message, "后生效") {
		t.Fatalf("第二次回传 = %+v", r)
	}
	var batches int64
	e.svc.DB.Model(&store.Batch{}).Count(&batches)
	if batches != 1 {
		t.Errorf("窗口内应只有 1 个批次，实际 %d", batches)
	}
	if e.process() != 0 {
		t.Error("批次已提前处理，不应再处理")
	}
	if cur := e.current(DefaultIdentity); cur["authorization"] != tok || cur["device_id"] != "DEV-001" {
		t.Errorf("当前值 = %v", cur)
	}
	if len(e.evs) != 2 || e.evs[0].Type != events.IdentityNew || e.evs[1].Type != events.ValueUpdated || len(e.evs[1].Fields) != 2 {
		t.Errorf("事件 = %+v", e.evs)
	}

	if r := e.sync("ninebot", map[string]string{"authorization": tok}); r.Result != ResultUnchanged {
		t.Errorf("值没变 = %+v", r)
	}
	var v store.Version
	e.svc.DB.Where("current = ?", true).Order("id").First(&v)
	if v.SeenCount != 3 {
		t.Errorf("同一个 token 共回传 3 次，SeenCount = %d", v.SeenCount)
	}

	tok2 := jwtToken(e.now.Add(72 * time.Hour))
	e.sync("ninebot", map[string]string{"authorization": tok2})
	e.now = e.now.Add(6 * time.Minute)
	e.process()
	if cur := e.current(DefaultIdentity); cur["authorization"] != tok2 || cur["device_id"] != "DEV-001" {
		t.Errorf("新值应替换当前值，其他字段不变：%v", cur)
	}
	var n int64
	e.svc.DB.Model(&store.Version{}).Where("current = ?", true).Count(&n)
	if n != 2 {
		t.Errorf("当前值应只有 2 个，实际 %d", n)
	}
}

func TestSensitiveValueIsSealed(t *testing.T) {
	e := newEnv(t, ninebot(t))
	tok := jwtToken(e.now.Add(time.Hour))
	e.sync("ninebot", map[string]string{"authorization": tok, "device_id": "DEV-001"})
	var vs []store.Version
	e.svc.DB.Order("id").Find(&vs)
	for _, v := range vs {
		if strings.Contains(v.Value, tok) {
			t.Error("敏感值不应以明文存储")
		}
	}
	sealed := 0
	for _, v := range vs {
		if v.Sealed {
			sealed++
		}
	}
	if sealed != 1 {
		t.Errorf("只有 authorization 是敏感字段，sealed = %d", sealed)
	}
}

func TestRejected(t *testing.T) {
	e := newEnv(t, ninebot(t))
	expired := jwtToken(e.now.Add(-time.Hour))
	r := e.sync("ninebot", map[string]string{"authorization": expired, "device_id": "DEV-001"})
	// 其余字段的新值照常收下，结果文字写清哪个字段没通过，不含值。
	if r.Result != ResultAccepted || r.Message != "收到 1 个新值，约 1 分钟后生效，authorization 未通过校验" ||
		!strings.Contains(r.Rejected["authorization"], "过期") || strings.Contains(r.Message, expired) {
		t.Fatalf("过期 JWT = %+v", r)
	}
	if len(e.evs) != 1 || e.evs[0].Type != events.ValueRejected {
		t.Errorf("事件 = %+v", e.evs)
	}
	e.sync("ninebot", map[string]string{"authorization": expired})
	var n int64
	e.svc.DB.Model(&store.Version{}).Where("status = ?", store.VersionRejected).Count(&n)
	if n != 1 {
		t.Errorf("同一个坏值一小时内只记一次，实际 %d", n)
	}
	if r := e.sync("ninebot", map[string]string{"device_id": "x"}); r.Result != ResultRejected || r.Message != "device_id 未通过校验" {
		t.Errorf("太短的 device_id = %+v", r)
	}
}

// 有字段被驳回时，其余字段照常判断是否到齐；这次回传没有新值、批次里也没有在等的值时，批次当场关掉。
func TestPartialRejectionAndIdleBatch(t *testing.T) {
	e := newEnv(t, ninebot(t))
	tok := jwtToken(e.now.Add(48 * time.Hour))
	expired := jwtToken(e.now.Add(-time.Hour))
	collecting := func() int64 {
		var n int64
		e.svc.DB.Model(&store.Batch{}).Where("status = ?", store.BatchCollecting).Count(&n)
		return n
	}

	r := e.sync("ninebot", map[string]string{"authorization": "not-a-jwt-xxxxxxxxxxxx", "device_id": "x"})
	if r.Result != ResultRejected || r.Message != "authorization、device_id 未通过校验" {
		t.Errorf("整条被驳回 = %+v", r)
	}
	if n := collecting(); n != 0 {
		t.Errorf("整条被驳回后收集中的批次 = %d，期望 0", n)
	}

	e.sync("ninebot", map[string]string{"authorization": tok})
	e.now = e.now.Add(10 * time.Second)
	// 带来的 authorization 过期了，但批次里已经有一个有效的，device_id 一到就算齐。
	r = e.sync("ninebot", map[string]string{"device_id": "DEV-001", "authorization": expired})
	if r.Result != ResultAccepted || r.Message != "收到 1 个新值，authorization 未通过校验" {
		t.Errorf("部分被驳回 = %+v", r)
	}
	if cur := e.current(DefaultIdentity); cur["device_id"] != "DEV-001" || cur["authorization"] != tok {
		t.Errorf("字段到齐后应当场生效：%v", cur)
	}

	e.now = e.now.Add(time.Minute)
	if r := e.sync("ninebot", map[string]string{"device_id": "DEV-001"}); r.Result != ResultUnchanged || collecting() != 0 {
		t.Errorf("值没变 = %+v，收集中 %d", r, collecting())
	}
	var ident store.Identity
	e.svc.DB.First(&ident)
	if !ident.LastSeenAt.Equal(e.now) {
		t.Errorf("值没变的回传也要当场更新最近回传时间：%v", ident.LastSeenAt)
	}
	r = e.sync("ninebot", map[string]string{"device_id": "DEV-001", "authorization": expired})
	if r.Result != ResultRejected || r.Message != "authorization 未通过校验，其余值未变化" || collecting() != 0 {
		t.Errorf("没变的值加被驳回的值 = %+v，收集中 %d", r, collecting())
	}

	// 批次里还有在等的值时，没有新值的回传不关它。
	e.sync("ninebot", map[string]string{"device_id": "DEV-002"})
	e.sync("ninebot", map[string]string{"device_id": "x"})
	if n := collecting(); n != 1 {
		t.Errorf("还有在等的值时收集中的批次 = %d，期望 1", n)
	}
}

func TestRejectedBatchIdentity(t *testing.T) {
	e := newEnv(t, ninebot(t))
	e.sync("ninebot", map[string]string{"authorization": "not-a-jwt-xxxxxxxxxxxx", "device_id": "x"})
	e.now = e.now.Add(2 * time.Minute)
	e.process()
	var identities int64
	e.svc.DB.Model(&store.Identity{}).Count(&identities)
	if identities != 0 {
		t.Errorf("全部被驳回的批次不应新建身份，实际 %d 个", identities)
	}

	// 身份已经存在时，被驳回的批次照常挂到它下面。
	e.sync("ninebot", map[string]string{"device_id": "DEV-001"})
	e.now = e.now.Add(2 * time.Minute)
	e.process()
	e.sync("ninebot", map[string]string{"device_id": "y"})
	e.now = e.now.Add(2 * time.Minute)
	e.process()
	var b store.Batch
	e.svc.DB.Order("id DESC").First(&b)
	if b.Status != store.BatchDone || b.IdentityID == nil {
		t.Errorf("已有身份时被驳回的批次 = %+v", b)
	}
	e.svc.DB.Model(&store.Identity{}).Count(&identities)
	if identities != 1 {
		t.Errorf("身份数 = %d，期望 1", identities)
	}
}

func TestBadInput(t *testing.T) {
	off := ninebot(t)
	off.Key, off.Name = "off", "停用"
	f := false
	off.Enabled = &f
	e := newEnv(t, ninebot(t), off)
	var bad *BadInputError
	if _, err := e.svc.Sync(context.Background(), e.sub, SyncInput{Source: "ninebot", Fields: map[string]string{"nope": "1"}}); !errors.As(err, &bad) {
		t.Errorf("未声明字段 err = %v", err)
	}
	if _, err := e.svc.Sync(context.Background(), e.sub, SyncInput{Source: "ninebot", Matcher: "nope", Fields: map[string]string{"device_id": "DEV-001"}}); !errors.As(err, &bad) {
		t.Errorf("不存在的匹配规则 err = %v", err)
	}
	for _, src := range []string{"missing", "off"} {
		if _, err := e.svc.Sync(context.Background(), e.sub, SyncInput{Source: src, Fields: map[string]string{"device_id": "DEV-001"}}); !errors.Is(err, ErrUnknownSource) {
			t.Errorf("%s err = %v", src, err)
		}
	}
	e.sub.AllSources, e.sub.SourceKeys = false, `["other"]`
	if _, err := e.svc.Sync(context.Background(), e.sub, SyncInput{Source: "ninebot", Fields: map[string]string{"device_id": "DEV-001"}}); !errors.Is(err, ErrUnknownSource) {
		t.Errorf("订阅看不到的来源 err = %v", err)
	}
}

func TestImmediateAndReview(t *testing.T) {
	d := ninebot(t)
	zero := 0
	d.MergeWindow = &zero
	e := newEnv(t, d)
	if r := e.sync("ninebot", map[string]string{"device_id": "DEV-001"}); r.Result != ResultAccepted {
		t.Fatal(r)
	}
	if cur := e.current(DefaultIdentity); cur["device_id"] != "DEV-001" {
		t.Errorf("合并窗口为 0 时应立即生效：%v", cur)
	}

	m := ninebot(t)
	m.Key, m.Review, m.MergeWindow = "manual", source.ReviewManual, &zero
	m.Matchers[0].Host, m.Matchers[1].Host = "a.example.com", "a.example.com"
	e = newEnv(t, m)
	r := e.sync("manual", map[string]string{"device_id": "DEV-002"})
	if !strings.Contains(r.Message, "审核") {
		t.Errorf("人工审核的提示 = %q", r.Message)
	}
	var v store.Version
	e.svc.DB.First(&v)
	if v.Status != store.VersionPendingReview || v.Current {
		t.Errorf("人工审核时不应直接生效：%+v", v)
	}
	if r := e.sync("manual", map[string]string{"device_id": "DEV-002"}); r.Result != ResultUnchanged {
		t.Errorf("待审核的同一个值再次回传 = %+v", r)
	}
}

func TestIdentityField(t *testing.T) {
	jd := source.Doc{
		Key: "jd", Name: "京东", IdentityField: "pt_pin",
		Matchers: []source.MatcherDoc{{Name: "api", Host: "*.jd.com"}},
		Fields: []source.FieldDoc{
			{Key: "pt_key", In: "cookie", Path: "pt_key", Sensitive: true},
			{Key: "pt_pin", In: "cookie", Path: "pt_pin"},
		},
	}
	e := newEnv(t, jd)
	e.sync("jd", map[string]string{"pt_key": "AAJ-1", "pt_pin": "jd_alice"})
	e.now = e.now.Add(6 * time.Minute)
	e.process()
	e.sync("jd", map[string]string{"pt_key": "AAJ-2"})
	e.now = e.now.Add(6 * time.Minute)
	e.process()
	if cur := e.current("jd_alice"); cur["pt_key"] != "AAJ-2" || cur["pt_pin"] != "jd_alice" {
		t.Errorf("缺身份字段的批次应沿用上次的身份：%v", cur)
	}
	var identities int64
	e.svc.DB.Model(&store.Identity{}).Count(&identities)
	if identities != 1 {
		t.Errorf("身份数 = %d，期望 1", identities)
	}
}

func TestProbe(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "good-token-1234567890":
			_, _ = w.Write([]byte(`{"code":0,"data":{"userId":"u-42"}}`))
		case "slow-token-1234567890":
			time.Sleep(1500 * time.Millisecond)
		default:
			_, _ = w.Write([]byte(`{"code":401}`))
		}
	}))
	defer ts.Close()

	d := source.Doc{
		Key: "svc", Name: "测试服务",
		Matchers: []source.MatcherDoc{{Name: "api", Host: "api.example.com"}},
		Fields:   []source.FieldDoc{{Key: "token", In: "header", Path: "Authorization", Sensitive: true}},
		Probe: &probe.Spec{URL: ts.URL + "/me", Headers: map[string]string{"Authorization": "{{.token}}"},
			Expect: "status == 200 && json.code == 0", Identity: "json.data.userId", Timeout: 1},
	}
	zero := 0
	d.MergeWindow = &zero

	e := newEnv(t, d)
	wake := e.svc.Wake()

	// 配置了有效性检测时，Sync 必须立即返回并触发唤醒通道，不阻塞在外部探测请求上。
	r := e.sync("svc", map[string]string{"token": "good-token-1234567890"})
	if r.Result != ResultAccepted || r.Message != "已接收 1 个字段，正在检测有效性" {
		t.Fatalf("带探测的回传回复 = %+v", r)
	}
	select {
	case <-wake:
	default:
		t.Error("带探测的就绪批次应触发 Wake 信号")
	}
	if n := e.process(); n != 1 {
		t.Fatalf("ProcessDue 处理数 = %d，期望 1", n)
	}
	if cur := e.current("u-42"); cur["token"] != "good-token-1234567890" {
		t.Errorf("探测通过时应生效，并用探测结果里的身份：%v", cur)
	}
	var ident store.Identity
	e.svc.DB.Where(map[string]any{"key": "u-42"}).First(&ident)
	if ident.ProbeStatus != store.ProbeStatusValid || ident.ProbeCheckedAt == nil {
		t.Errorf("探测通过生效后应记录身份探测状态：%+v", ident)
	}

	r = e.sync("svc", map[string]string{"token": "bad-token-1234567890"})
	if r.Result != ResultAccepted || r.Message != "已接收 1 个字段，正在检测有效性" {
		t.Fatalf("待探测回传回复 = %+v", r)
	}
	select {
	case <-wake:
	default:
	}
	e.process()
	var bad store.Version
	e.svc.DB.Where("status = ?", store.VersionRejected).First(&bad)
	if bad.ID == 0 || !strings.Contains(bad.Reason, "检测未通过") {
		t.Errorf("探测不通过应驳回：%+v", bad)
	}
	if cur := e.current("u-42"); cur["token"] != "good-token-1234567890" {
		t.Errorf("驳回不应影响当前值：%v", cur)
	}
	if last := e.evs[len(e.evs)-1]; last.Type != events.ValueRejected {
		t.Errorf("应发出驳回事件：%+v", last)
	}

	// 慢探测（1.5s 超时）场景：Sync 必须在毫秒级返回，不阻塞在外部 HTTP 请求上。
	start := time.Now()
	r = e.sync("svc", map[string]string{"token": "slow-token-1234567890"})
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("带慢探测的 Sync 不应同步阻塞，耗时 %v", elapsed)
	}
	if r.Result != ResultAccepted || r.Message != "已接收 1 个字段，正在检测有效性" {
		t.Fatalf("慢探测 Sync 回复 = %+v", r)
	}
	e.process()
	var slow store.Version
	e.svc.DB.Where("status = ?", store.VersionPendingReview).First(&slow)
	if slow.ID == 0 || !strings.Contains(slow.Reason, "检测失败") {
		t.Errorf("探测超时应转人工审核：%+v", slow)
	}
}

func TestProcessNow(t *testing.T) {
	e := newEnv(t, ninebot(t))
	tok := jwtToken(e.now.Add(48 * time.Hour))
	e.sync("ninebot", map[string]string{"authorization": tok})
	var b store.Batch
	e.svc.DB.First(&b)
	if done, err := e.svc.ProcessNow(context.Background(), b.ID); err != nil || !done {
		t.Fatalf("立即处理 = %v, %v", done, err)
	}
	if cur := e.current(DefaultIdentity); cur["authorization"] != tok {
		t.Errorf("立即处理后的当前值 = %v", cur)
	}
	if done, _ := e.svc.ProcessNow(context.Background(), b.ID); done {
		t.Error("已处理的批次不应再处理")
	}
	if _, err := e.svc.ProcessNow(context.Background(), 999); !errors.Is(err, ErrBatchNotFound) {
		t.Errorf("不存在的批次 = %v", err)
	}
}

func TestMultiAccountSwitchAndBatchIsolation(t *testing.T) {
	zero := 0
	doc := source.Doc{
		Key: "shop", Name: "多账号示例", IdentityField: "uid", MergeWindow: &zero,
		Matchers: []source.MatcherDoc{{Name: "api", Host: "api.shop.example.com"}},
		Fields: []source.FieldDoc{
			{Key: "uid", In: "cookie", Path: "uid"},
			{Key: "token", In: "cookie", Path: "token", Sensitive: true},
		},
	}
	e := newEnv(t, doc)

	// Alice 首次登录，随后切到 Bob，再切回 Alice 并刷新 token（uid 未变）。
	e.sync("shop", map[string]string{"uid": "alice", "token": "tokAliceFirst"})
	e.sync("shop", map[string]string{"uid": "bob", "token": "tokBobFirst"})
	if r := e.sync("shop", map[string]string{"uid": "alice", "token": "tokAliceSecond"}); r.Result != ResultAccepted {
		t.Fatalf("切回 Alice 刷新 token = %+v", r)
	}

	aliceCur := e.current("alice")
	bobCur := e.current("bob")
	if aliceCur["token"] != "tokAliceSecond" || aliceCur["uid"] != "alice" {
		t.Errorf("Alice 刷新后当前值错误：%v", aliceCur)
	}
	if bobCur["token"] != "tokBobFirst" || bobCur["uid"] != "bob" {
		t.Errorf("Bob 不应被 Alice 的新 token 覆盖：%v", bobCur)
	}

	// Alice 紧接着回传未变化的值，应当更新 Alice 的最近回传时间而非 Bob，且结果为 unchanged。
	e.now = e.now.Add(2 * time.Minute)
	if r := e.sync("shop", map[string]string{"uid": "alice", "token": "tokAliceSecond"}); r.Result != ResultUnchanged {
		t.Errorf("Alice 重复回传应为 unchanged：%+v", r)
	}
	var aliceIdent, bobIdent store.Identity
	e.svc.DB.Where(map[string]any{"key": "alice"}).First(&aliceIdent)
	e.svc.DB.Where(map[string]any{"key": "bob"}).First(&bobIdent)
	if !aliceIdent.LastSeenAt.Equal(e.now) || bobIdent.LastSeenAt.Equal(e.now) {
		t.Errorf("未变化回传应只更新 Alice 时间：alice=%v bob=%v now=%v", aliceIdent.LastSeenAt, bobIdent.LastSeenAt, e.now)
	}

	// 合并窗口大于 0 时，不同账号在同一窗口内的半成品回传不得并入同一批次。
	win := 60
	docWin := source.Doc{
		Key: "shopwin", Name: "合并窗口隔离", IdentityField: "uid", MergeWindow: &win,
		Matchers: []source.MatcherDoc{{Name: "api", Host: "win.shop.example.com"}},
		Fields: []source.FieldDoc{
			{Key: "uid", In: "cookie", Path: "uid"},
			{Key: "token", In: "cookie", Path: "token", Sensitive: true},
			{Key: "extra", In: "header", Path: "X-Extra"},
		},
	}
	eWin := newEnv(t, docWin)
	eWin.sync("shopwin", map[string]string{"uid": "alice", "token": "tokAliceWin"})
	eWin.sync("shopwin", map[string]string{"uid": "bob", "token": "tokBobWin"})
	var collecting int64
	eWin.svc.DB.Model(&store.Batch{}).Where("status = ?", store.BatchCollecting).Count(&collecting)
	if collecting != 2 {
		t.Fatalf("两个账号应各自拥有独立的收集批次，实际 %d", collecting)
	}
	eWin.sync("shopwin", map[string]string{"uid": "alice", "extra": "extAlice"})
	eWin.sync("shopwin", map[string]string{"uid": "bob", "extra": "extBob"})
	if cur := eWin.current("alice"); cur["token"] != "tokAliceWin" || cur["extra"] != "extAlice" {
		t.Errorf("窗口隔离后 Alice 当前值错误：%v", cur)
	}
	if cur := eWin.current("bob"); cur["token"] != "tokBobWin" || cur["extra"] != "extBob" {
		t.Errorf("窗口隔离后 Bob 当前值错误：%v", cur)
	}
}

func TestSharedFieldAcrossAccounts(t *testing.T) {
	zero := 0
	doc := source.Doc{
		Key: "shared", Name: "共享设备字段", IdentityField: "uid", MergeWindow: &zero,
		Matchers: []source.MatcherDoc{{Name: "api", Host: "api.shared.example.com"}},
		Fields: []source.FieldDoc{
			{Key: "uid", In: "header", Path: "X-Uid"},
			{Key: "token", In: "header", Path: "Authorization", Sensitive: true},
			{Key: "device_id", In: "body_json", Path: "deviceId"},
		},
		Outputs: []source.OutputDoc{
			{Name: "APP_CRED", Template: "{{.token}}&{{.device_id}}"},
		},
	}
	e := newEnv(t, doc)

	const sharedDev = "DEV-SHARED-PHONE"
	e.sync("shared", map[string]string{"uid": "alice", "token": "tokAlice", "device_id": sharedDev})
	e.sync("shared", map[string]string{"uid": "bob", "token": "tokBob", "device_id": sharedDev})

	tpl, err := rules.ParseTemplate(doc.Outputs[0].Template)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"alice": "tokAlice&" + sharedDev,
		"bob":   "tokBob&" + sharedDev,
	} {
		cur := e.current(name)
		if cur["device_id"] != sharedDev {
			t.Errorf("%s 缺少共享字段 device_id：%v", name, cur)
		}
		rendered, err := tpl.Render(cur)
		if err != nil || rendered != want {
			t.Errorf("%s 输出模板渲染失败：got=%q err=%v want=%q", name, rendered, err, want)
		}
	}

	// Bob 先单独回传 uid 与 token，再在不带 uid 的后续请求里回传共享 device_id，仍须写入 Bob。
	eSplit := newEnv(t, doc)
	eSplit.sync("shared", map[string]string{"uid": "alice", "token": "tokAlice", "device_id": sharedDev})
	eSplit.sync("shared", map[string]string{"uid": "bob", "token": "tokBob"})
	if r := eSplit.sync("shared", map[string]string{"device_id": sharedDev}); r.Result != ResultAccepted {
		t.Fatalf("Bob 补传共享 device_id 不应被跨身份跳过：%+v", r)
	}
	if cur := eSplit.current("bob"); cur["device_id"] != sharedDev {
		t.Errorf("Bob 补传后缺少 device_id：%v", cur)
	}

	// 依赖主动探测定身份的来源，同设备两账号共享 device_id 时也不能跳过第二个账号的 device_id。
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "tokAliceProbe", "tokAliceProbeNew":
			_, _ = w.Write([]byte(`{"code":0,"user":"alice"}`))
		case "tokBobProbe":
			_, _ = w.Write([]byte(`{"code":0,"user":"bob"}`))
		default:
			_, _ = w.Write([]byte(`{"code":401}`))
		}
	}))
	defer ts.Close()

	probeDoc := source.Doc{
		Key: "probeshared", Name: "探测共享字段", MergeWindow: &zero,
		Matchers: []source.MatcherDoc{{Name: "api", Host: "api.probe.example.com"}},
		Fields: []source.FieldDoc{
			{Key: "token", In: "header", Path: "Authorization", Sensitive: true},
			{Key: "device_id", In: "body_json", Path: "deviceId"},
		},
		Outputs: []source.OutputDoc{
			{Name: "PROBE_CRED", Template: "{{.token}}&{{.device_id}}"},
		},
		Probe: &probe.Spec{
			URL:      ts.URL + "/me",
			Headers:  map[string]string{"Authorization": "{{.token}}"},
			Expect:   "status == 200 && json.code == 0",
			Identity: "json.user",
			Timeout:  2,
		},
	}
	eProbe := newEnv(t, probeDoc)
	eProbe.sync("probeshared", map[string]string{"token": "tokAliceProbe", "device_id": sharedDev})
	eProbe.process()
	eProbe.sync("probeshared", map[string]string{"token": "tokBobProbe", "device_id": sharedDev})
	eProbe.process()
	if cur := eProbe.current("bob"); cur["token"] != "tokBobProbe" || cur["device_id"] != sharedDev {
		t.Errorf("探测来源中 Bob 缺少共享字段：%v", cur)
	}
	// Alice 刷新 token 且 device_id 不变：Alice 更新 token，且不会为 device_id 制造重复版本。
	eProbe.sync("probeshared", map[string]string{"token": "tokAliceProbeNew", "device_id": sharedDev})
	eProbe.process()
	if cur := eProbe.current("alice"); cur["token"] != "tokAliceProbeNew" || cur["device_id"] != sharedDev {
		t.Errorf("探测来源中 Alice 刷新后当前值错误：%v", cur)
	}
	var aliceIdent store.Identity
	eProbe.svc.DB.Where(map[string]any{"key": "alice"}).First(&aliceIdent)
	var devField store.Field
	eProbe.svc.DB.Where(map[string]any{"key": "device_id"}).First(&devField)
	var devVerCount int64
	eProbe.svc.DB.Model(&store.Version{}).Where("identity_id = ? AND field_id = ?", aliceIdent.ID, devField.ID).Count(&devVerCount)
	if devVerCount != 1 {
		t.Errorf("Alice 的 device_id 不应产生重复版本，实际 %d 条", devVerCount)
	}
}

func TestConcurrentSyncDuringProbe(t *testing.T) {
	inProbe := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeCalls atomic.Int32
	var inProbeOnce sync.Once

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeCalls.Add(1)
		if r.Header.Get("Authorization") == "tokSlowFirst" {
			inProbeOnce.Do(func() { close(inProbe) })
			<-releaseProbe
		}
		_, _ = w.Write([]byte(`{"code":0,"user":"alice"}`))
	}))
	defer ts.Close()

	win := 60
	doc := source.Doc{
		Key: "slowsvc", Name: "慢探测服务", MergeWindow: &win,
		Matchers: []source.MatcherDoc{{Name: "api", Host: "api.slow.example.com"}},
		Fields: []source.FieldDoc{
			{Key: "token", In: "header", Path: "Authorization", Sensitive: true},
			{Key: "device_id", In: "body_json", Path: "deviceId"},
		},
		Probe: &probe.Spec{
			URL:      ts.URL + "/check",
			Headers:  map[string]string{"Authorization": "{{.token}}"},
			Expect:   "status == 200 && json.code == 0",
			Identity: "json.user",
			Timeout:  5,
		},
	}

	e := newEnv(t, doc)
	// 用带锁的时钟与事件列表，确保并发测试在 -race 下无数据竞争。
	var clockMu sync.Mutex
	curNow := e.now
	e.svc.Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	var evMu sync.Mutex
	bus := &events.Bus{}
	bus.Subscribe(func(ev events.Event) {
		evMu.Lock()
		e.evs = append(e.evs, ev)
		evMu.Unlock()
	})
	e.svc.Bus = bus

	// 首次回传仅带 token，进入收集中的首个批次。
	if r := e.sync("slowsvc", map[string]string{"token": "tokSlowFirst"}); r.Result != ResultAccepted {
		t.Fatalf("首次回传 = %+v", r)
	}
	var firstBatch store.Batch
	if err := e.svc.DB.Order("id ASC").First(&firstBatch).Error; err != nil {
		t.Fatal(err)
	}

	// 后台 goroutine 立即处理首个批次，并卡在慢探测 HTTP 请求里。
	procDone := make(chan error, 1)
	go func() {
		done, err := e.svc.ProcessNow(context.Background(), firstBatch.ID)
		if err == nil && !done {
			err = errors.New("首个批次未被认领")
		}
		procDone <- err
	}()

	select {
	case <-inProbe:
	case <-time.After(3 * time.Second):
		t.Fatal("等待进入探测超时")
	}

	// 探测进行中时，首个批次状态应已原子切换为 processing，重复认领直接返回 false。
	var midBatch store.Batch
	if err := e.svc.DB.First(&midBatch, firstBatch.ID).Error; err != nil {
		t.Fatal(err)
	}
	if midBatch.Status != store.BatchProcessing {
		t.Errorf("探测进行中批次状态 = %q，期望 %q", midBatch.Status, store.BatchProcessing)
	}
	if claimedAgain, err := e.svc.ProcessNow(context.Background(), firstBatch.ID); err != nil || claimedAgain {
		t.Errorf("processing 中的批次不应被再次认领：claimed=%v err=%v", claimedAgain, err)
	}
	if calls := probeCalls.Load(); calls != 1 {
		t.Errorf("重复认领不应触发第二次探测，实际探测次数 = %d", calls)
	}

	// 探测进行中时再来一条新回传：因为旧批次已不是 collecting，新值必须落入独立的新批次。
	if r := e.sync("slowsvc", map[string]string{"device_id": "DEV-CONCURRENT"}); r.Result != ResultAccepted {
		t.Fatalf("探测期间并发回传 = %+v", r)
	}
	var allBatches []store.Batch
	if err := e.svc.DB.Order("id ASC").Find(&allBatches).Error; err != nil {
		t.Fatal(err)
	}
	if len(allBatches) != 2 || allBatches[0].ID == allBatches[1].ID || allBatches[1].Status != store.BatchCollecting {
		t.Fatalf("探测期间的新回传应落入独立的新收集批次：%+v", allBatches)
	}

	// 放行慢探测，等待首个批次完成。
	close(releaseProbe)
	if err := <-procDone; err != nil {
		t.Fatalf("首个批次处理失败：%v", err)
	}

	// 推进时钟后由 ProcessDue 处理第二个批次；两个批次都应完成且没有任何残留的 pending 版本。
	clockMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	clockMu.Unlock()
	if n := e.process(); n != 1 {
		t.Fatalf("应处理第二个批次，实际处理数 = %d", n)
	}

	var pendingCount int64
	e.svc.DB.Model(&store.Version{}).Where("status = ?", store.VersionPending).Count(&pendingCount)
	if pendingCount != 0 {
		t.Errorf("不应残留 pending 版本，实际 %d", pendingCount)
	}
	e.svc.DB.Order("id ASC").Find(&allBatches)
	for _, b := range allBatches {
		if b.Status != store.BatchDone {
			t.Errorf("批次 %d 状态 = %q，期望 done", b.ID, b.Status)
		}
	}
	if cur := e.current("alice"); cur["token"] != "tokSlowFirst" || cur["device_id"] != "DEV-CONCURRENT" {
		t.Errorf("并发回传全部处理后的当前值不对：%v", cur)
	}

	// 模拟进程异常退出遗留超时的 processing 批次，ProcessDue 应自动回收并完成处理。
	e.sync("slowsvc", map[string]string{"device_id": "DEV-RECOVERED"})
	var stuck store.Batch
	e.svc.DB.Order("id DESC").First(&stuck)
	staleTime := curNow.Add(-batchStuckAfter - time.Minute)
	if err := e.svc.DB.Model(&stuck).Updates(map[string]any{"status": store.BatchProcessing, "processed_at": staleTime}).Error; err != nil {
		t.Fatal(err)
	}
	if n := e.process(); n != 1 {
		t.Fatalf("超时的 processing 批次应被回收处理，实际处理数 = %d", n)
	}
	if cur := e.current("alice"); cur["device_id"] != "DEV-RECOVERED" {
		t.Errorf("超时回收后当前值 = %v", cur)
	}
}
