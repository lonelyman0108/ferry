package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/store"
)

type recorder struct {
	mu   sync.Mutex
	reqs []recorded
}

type recorded struct {
	path string
	body map[string]any
	sig  string
}

func (r *recorder) server(t *testing.T) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		r.mu.Lock()
		r.reqs = append(r.reqs, recorded{path: req.URL.Path, body: body, sig: req.Header.Get("X-Ferry-Signature")})
		r.mu.Unlock()
		if strings.Contains(req.URL.Path, "/botbad/") {
			_, _ = w.Write([]byte(`{"ok":false,"description":"Unauthorized"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"ok":true}`))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestSend(t *testing.T) {
	rec := &recorder{}
	ts := rec.server(t)
	ctx := context.Background()
	m := Message{Event: "x", Title: "标题", Body: "正文", Link: "surge:///install-module?url=x", At: time.Now()}

	if err := Send(ctx, nil, KindBark, Config{Server: ts.URL + "/", DeviceKey: "dk"}, m); err != nil {
		t.Fatal(err)
	}
	b := rec.reqs[0]
	if b.path != "/push" || b.body["device_key"] != "dk" || b.body["url"] != m.Link || b.body["group"] != "Ferry" {
		t.Errorf("Bark 请求 = %+v", b)
	}

	if err := Send(ctx, nil, KindTelegram, Config{APIBase: ts.URL, BotToken: "123:abc", ChatID: "42"}, m); err != nil {
		t.Fatal(err)
	}
	tg := rec.reqs[1]
	if tg.path != "/bot123:abc/sendMessage" || tg.body["chat_id"] != "42" || !strings.Contains(tg.body["text"].(string), m.Link) {
		t.Errorf("Telegram 请求 = %+v", tg)
	}
	if err := Send(ctx, nil, KindTelegram, Config{APIBase: ts.URL, BotToken: "bad", ChatID: "42"}, m); err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Errorf("Telegram 返回 ok=false 时应报错：%v", err)
	}

	if err := Send(ctx, nil, KindWebhook, Config{URL: ts.URL + "/hook", Secret: "s"}, m); err != nil {
		t.Fatal(err)
	}
	if wh := rec.reqs[3]; wh.body["title"] != "标题" || !strings.HasPrefix(wh.sig, "sha256=") {
		t.Errorf("Webhook 请求 = %+v", wh)
	}

	err := Send(ctx, nil, KindTelegram, Config{APIBase: "http://127.0.0.1:1", BotToken: "999:secret-bot-token", ChatID: "1"}, m)
	if err == nil || strings.Contains(err.Error(), "secret-bot-token") {
		t.Errorf("连不上时不应带出 bot token：%v", err)
	}
}

func TestValidate(t *testing.T) {
	bad := map[string]Config{
		KindBark:     {Server: "x", DeviceKey: "k"},
		KindTelegram: {BotToken: "t"},
		KindWebhook:  {URL: "ftp://x"},
		"sms":        {},
	}
	for kind, c := range bad {
		if Validate(kind, c) == nil {
			t.Errorf("%s %+v 应当不合法", kind, c)
		}
	}
	if Validate(KindBark, Config{DeviceKey: "k"}) != nil {
		t.Error("Bark 服务器可以不填")
	}
}

func TestFormatHasNoValues(t *testing.T) {
	exp := time.Now().Add(20 * time.Hour)
	cases := []events.Event{
		{Type: events.ValueUpdated, SourceName: "九号出行", IdentityKey: "default", Fields: []string{"authorization", "device_id"}},
		{Type: events.ValueRejected, SourceName: "九号出行", Fields: []string{"authorization"}, Detail: "JWT 已过期"},
		{Type: events.ValueExpiring, SourceName: "九号出行", IdentityKey: "default", Fields: []string{"authorization"}, ExpiresAt: &exp},
		{Type: events.MitmChanged, Subject: "iPhone", Link: "surge:///install-module?url=x"},
		{Type: events.PushFailed, SourceKey: "ninebot", Detail: "青龙：连接失败"},
	}
	for _, e := range cases {
		m := Format(e)
		if m.Title == "" || m.Body == "" {
			t.Errorf("%s 文案为空：%+v", e.Type, m)
		}
	}
	if m := Format(cases[2]); !strings.Contains(m.Body, "过期") {
		t.Errorf("过期提醒 = %+v", m)
	}
	if m := Format(cases[3]); m.Link == "" || !strings.Contains(m.Body, "iPhone") {
		t.Errorf("MITM 变化提醒要带安装链接：%+v", m)
	}
}

func TestDispatchRules(t *testing.T) {
	rec := &recorder{}
	ts := rec.server(t)
	st, err := store.Open(config.Database{Driver: config.DriverSQLite, DSN: filepath.Join(t.TempDir(), "f.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_ = st.Migrate()
	cfgs := map[uint]Config{}
	mk := func(name string, enabled bool) store.Channel {
		c := store.Channel{Name: name, Kind: KindWebhook, Config: "x", Enabled: enabled}
		st.DB.Create(&c)
		cfgs[c.ID] = Config{URL: ts.URL + "/" + name}
		return c
	}
	a, b, off := mk("a", true), mk("b", true), mk("off", true)
	st.DB.Model(&off).Update("enabled", false)
	rule := func(evs, srcs string, chans string) {
		st.DB.Create(&store.NotifyRule{Name: "r", Events: evs, SourceKeys: srcs, ChannelIDs: chans, Enabled: true})
	}
	rule(`["push.failed","value.rejected"]`, `[]`, `[`+itoa(a.ID)+`,`+itoa(off.ID)+`]`)
	rule(`["value.rejected"]`, `["ninebot"]`, `[`+itoa(a.ID)+`,`+itoa(b.ID)+`]`)
	st.DB.Create(&store.NotifyRule{Name: "停用", Events: `["value.updated"]`, SourceKeys: `[]`, ChannelIDs: `[` + itoa(a.ID) + `]`, Enabled: false})

	var audits []string
	svc := &Service{DB: st.DB, Decrypt: func(c store.Channel) (Config, error) { return cfgs[c.ID], nil }, Audit: func(action, target, detail string) {
		audits = append(audits, action+" "+target+" "+detail)
	}}
	ctx := context.Background()
	svc.Dispatch(ctx, events.Event{Type: events.ValueRejected, SourceKey: "ninebot"})
	paths := map[string]int{}
	for _, r := range rec.reqs {
		paths[r.path]++
	}
	if paths["/a"] != 1 || paths["/b"] != 1 || paths["/off"] != 0 {
		t.Errorf("两条规则都命中时每个渠道只发一次、停用渠道不发：%v", paths)
	}
	rec.reqs = nil
	svc.Dispatch(ctx, events.Event{Type: events.ValueRejected, SourceKey: "jd"})
	if len(rec.reqs) != 1 || rec.reqs[0].path != "/a" {
		t.Errorf("来源过滤：%+v", rec.reqs)
	}
	rec.reqs = nil
	svc.Dispatch(ctx, events.Event{Type: events.ValueUpdated, SourceKey: "ninebot"})
	if len(rec.reqs) != 0 {
		t.Errorf("停用的规则不应发：%+v", rec.reqs)
	}
	if len(audits) != 3 || !strings.HasSuffix(audits[0], " ok") {
		t.Errorf("审计 = %v", audits)
	}
}

func itoa(n uint) string { b, _ := json.Marshal(n); return string(b) }

func TestNormalizeBarkURL(t *testing.T) {
	cases := map[string][2]string{
		"https://api.day.app/abcKEY":              {"https://api.day.app", "abcKEY"},
		"https://notify.example.com/bark/abcKEY/": {"https://notify.example.com/bark", "abcKEY"},
	}
	for in, want := range cases {
		c := Normalize(KindBark, Config{URL: in})
		if c.Server != want[0] || c.DeviceKey != want[1] || c.URL != "" {
			t.Errorf("%s => %+v", in, c)
		}
	}
}

func TestRejectsHTMLAndInvalidJSON200Responses(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/html"):
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>502 Bad Gateway</body></html>"))
		case strings.HasPrefix(r.URL.Path, "/empty-json"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case strings.HasPrefix(r.URL.Path, "/bark-err"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":400,"message":"invalid device key"}`))
		}
	}))
	defer ts.Close()
	ctx := context.Background()
	m := Message{Event: "test", Title: "标题", Body: "正文", At: time.Now()}

	if err := Send(ctx, nil, KindBark, Config{Server: ts.URL + "/html", DeviceKey: "dk"}, m); err == nil {
		t.Error("Bark 收到 HTTP 200 HTML 错页不应判为成功")
	}
	if err := Send(ctx, nil, KindBark, Config{Server: ts.URL + "/empty-json", DeviceKey: "dk"}, m); err == nil {
		t.Error("Bark 收到缺少 code=200 的空 JSON 不应判为成功")
	}
	if err := Send(ctx, nil, KindBark, Config{Server: ts.URL + "/bark-err", DeviceKey: "dk"}, m); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("Bark 业务错误应报错：%v", err)
	}
	if err := Send(ctx, nil, KindTelegram, Config{APIBase: ts.URL + "/html", BotToken: "1:a", ChatID: "1"}, m); err == nil {
		t.Error("Telegram 收到 HTTP 200 HTML 错页不应判为成功")
	}
	if err := Send(ctx, nil, KindTelegram, Config{APIBase: ts.URL + "/empty-json", BotToken: "1:a", ChatID: "1"}, m); err == nil {
		t.Error("Telegram 收到缺少 ok=true 的空 JSON 不应判为成功")
	}
}

func TestAdminURLLinksAndShutdownWait(t *testing.T) {
	if err := ValidateAdminURL("https://ferry.example.com/"); err != nil {
		t.Fatalf("合法 admin_url 校验失败：%v", err)
	}
	if err := ValidateAdminURL("ftp://ferry.example.com"); err == nil {
		t.Error("非法协议 admin_url 应报错")
	}

	const adminBase = "https://ferry.example.com/"
	cases := []struct {
		ev       events.Event
		wantLink string
	}{
		{
			ev:       events.Event{Type: events.ValuePendingReview, SourceID: 3, IdentityID: 9, SourceName: "九号"},
			wantLink: "https://ferry.example.com/sources/3?identity=9",
		},
		{
			ev:       events.Event{Type: events.PushFailed, SourceID: 3, DestinationID: 5, SourceName: "九号", Detail: "连接失败"},
			wantLink: "https://ferry.example.com/destinations/5",
		},
		{
			ev:       events.Event{Type: events.ValueExpiring, SourceID: 3, IdentityID: 9, SourceName: "九号"},
			wantLink: "https://ferry.example.com/sources/3?identity=9",
		},
		{
			ev:       events.Event{Type: events.ValueInvalid, SourceID: 3, IdentityID: 9, SourceName: "九号", Detail: "检测未通过"},
			wantLink: "https://ferry.example.com/sources/3?identity=9",
		},
		{
			ev:       events.Event{Type: events.MitmChanged, SubscriptionID: 7, Subject: "iPhone"},
			wantLink: "https://ferry.example.com/subscriptions/7",
		},
		{
			ev:       events.Event{Type: events.MitmChanged, SubscriptionID: 7, Subject: "iPhone", Link: "surge:///install-module?url=x"},
			wantLink: "surge:///install-module?url=x",
		},
	}
	for _, tc := range cases {
		m := FormatWithAdminURL(tc.ev, adminBase)
		if m.Link != tc.wantLink {
			t.Errorf("事件 %s Link = %q，期望 %q", tc.ev.Type, m.Link, tc.wantLink)
		}
	}

	// 验证 Dispatch 从 settings 表读取 network.admin_url，以及 OnEvent + Wait 优雅等待在途发送完成。
	entered := make(chan struct{})
	release := make(chan struct{})
	var gotLink string
	var linkMu sync.Mutex
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload Message
		_ = json.NewDecoder(r.Body).Decode(&payload)
		linkMu.Lock()
		gotLink = payload.Link
		linkMu.Unlock()
		close(entered)
		<-release
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	st, err := store.Open(config.Database{Driver: config.DriverSQLite, DSN: filepath.Join(t.TempDir(), "notify.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_ = st.Migrate()
	st.DB.Save(&store.Setting{Key: SettingAdminURL, Value: adminBase, UpdatedAt: time.Now()})
	ch := store.Channel{Name: "wh", Kind: KindWebhook, Config: "x", Enabled: true}
	st.DB.Create(&ch)
	st.DB.Create(&store.NotifyRule{
		Name: "invalid", Events: `["value.invalid"]`, SourceKeys: `[]`, ChannelIDs: `[` + itoa(ch.ID) + `]`, Enabled: true,
	})

	svc := &Service{
		DB:      st.DB,
		Decrypt: func(store.Channel) (Config, error) { return Config{URL: ts.URL}, nil },
	}
	svc.OnEvent(events.Event{Type: events.ValueInvalid, SourceID: 2, IdentityID: 4, SourceName: "九号", Detail: "已失效"})

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("等待后台通知请求进入超时")
	}

	shortCtx, cancelShort := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelShort()
	if err := svc.Wait(shortCtx); err == nil {
		t.Error("在途通知未结束时 Wait 应超时返回错误")
	}

	close(release)
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelWait()
	if err := svc.Wait(waitCtx); err != nil {
		t.Fatalf("放行后 Wait 应正常返回：%v", err)
	}
	linkMu.Lock()
	defer linkMu.Unlock()
	if gotLink != "https://ferry.example.com/sources/2?identity=4" {
		t.Errorf("通知直达链接 = %q，期望 https://ferry.example.com/sources/2?identity=4", gotLink)
	}
}
