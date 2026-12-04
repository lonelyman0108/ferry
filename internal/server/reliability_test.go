package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonelyman0108/ferry/internal/config"
	"github.com/lonelyman0108/ferry/internal/events"
	"github.com/lonelyman0108/ferry/internal/probe"
	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/sourcecheck"
	"github.com/lonelyman0108/ferry/internal/store"
)

func TestSSEEventsStreamAndDisconnect(t *testing.T) {
	h := ready(t)
	h.srv.sseHeartbeat = 25 * time.Millisecond

	// 只读 API 令牌禁止访问 SSE 事件流。
	var tok createdToken
	h.do("POST", "/api/v1/tokens", map[string]string{"name": "sse-deny"}, &tok)
	bearer := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	if code := bearer.do("GET", "/api/v1/events", nil, nil, "Authorization", "Bearer "+tok.Token); code != 403 {
		t.Fatalf("API 令牌访问 /events = %d，期望 403", code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.ts.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("GET /events = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	scanner := bufio.NewScanner(resp.Body)
	lines := make(chan string, 32)
	go func() {
		defer close(lines)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()

	waitLine := func(match func(string) bool, desc string) string {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("事件流提前关闭，等待 %s", desc)
				}
				if match(line) {
					return line
				}
			case <-deadline:
				t.Fatalf("等待 %s 超时", desc)
			}
		}
	}

	waitLine(func(s string) bool { return s == ": connected" }, "连接确认注释")
	waitLine(func(s string) bool { return s == ": ping" }, "心跳注释")

	// 发布带敏感文字详情的事件，SSE 必须只下发非敏感元数据，绝不泄露 Detail。
	h.srv.Bus.Publish(events.Event{
		Type:           events.ValueUpdated,
		At:             time.Now().UTC(),
		SourceID:       7,
		IdentityID:     11,
		SubscriptionID: 3,
		DestinationID:  5,
		Detail:         "SUPER-SECRET-TOKEN-VALUE",
	})

	dataLine := waitLine(func(s string) bool { return strings.HasPrefix(s, "data: ") }, "事件数据行")
	if strings.Contains(dataLine, "SUPER-SECRET-TOKEN-VALUE") {
		t.Fatalf("SSE 数据行泄露敏感详情：%s", dataLine)
	}
	var got sseEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(dataLine, "data: ")), &got); err != nil {
		t.Fatalf("解析 SSE JSON 失败：%v (%s)", err, dataLine)
	}
	if got.Type != events.ValueUpdated || got.SourceID != 7 || got.IdentityID != 11 || got.SubscriptionID != 3 || got.DestinationID != 5 || got.Time.IsZero() {
		t.Errorf("SSE 事件内容不对：%+v", got)
	}

	// 客户端断开后，hub 中应清理订阅者。
	cancel()
	_ = resp.Body.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.srv.sseHub.count() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if h.srv.sseHub.count() != 0 {
		t.Errorf("断开后仍残留 %d 个 SSE 订阅者", h.srv.sseHub.count())
	}
}

func TestIdentityProbeNoteReviewAndDelete(t *testing.T) {
	var probeOK atomic.Bool
	probeOK.Store(true)
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if probeOK.Load() {
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":401,"msg":"登录已失效"}`))
	}))
	defer probeSrv.Close()

	probeURL, err := url.Parse(probeSrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	h := ready(t)
	var ep endpointView
	h.do("POST", "/api/v1/endpoints", map[string]string{"name": "lan", "base_url": h.ts.URL}, &ep)

	zero := 0
	doc := source.Doc{
		Key:         "app",
		Name:        "测试应用",
		Description: "打开测试应用首页刷新登录态",
		MergeWindow: &zero,
		Notify:      source.NotifyAlways,
		Review:      source.ReviewAuto,
		Matchers:    []source.MatcherDoc{{Name: "api", Host: probeURL.Hostname()}},
		Fields: []source.FieldDoc{
			{Key: "token", Name: "令牌", In: "header", Path: "Authorization", Type: source.TypeText, Sensitive: true},
			{Key: "uid", Name: "账号", In: "query", Path: "uid", Type: source.TypeText},
		},
		Outputs: []source.OutputDoc{{Name: "APP_TOKEN", Template: "{{.token}}"}},
		Probe: &probe.Spec{
			URL:    probeSrv.URL + "/check",
			Expect: "status == 200 && json.code == 0",
		},
	}
	var src sourceView
	if code := h.do("POST", "/api/v1/sources", doc, &src); code != 201 {
		t.Fatalf("创建来源 = %d", code)
	}
	var sv subscriptionView
	h.do("POST", "/api/v1/subscriptions", map[string]any{"name": "iPhone", "client": "surge", "endpoint_id": ep.ID, "all_sources": true}, &sv)
	subToken := strings.Split(strings.TrimPrefix(sv.Links.SubscriptionURL, h.ts.URL+"/sub/"), "/")[0]

	// 写入有效身份与当前值（通过直接同步后立即处理批次完成入库）。
	phone := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	if code := phone.do("POST", "/api/v1/sync", map[string]any{
		"source": "app",
		"fields": map[string]string{"token": "sample-value-alpha", "uid": "u-alpha"},
	}, nil, subscriptionHeader, subToken); code != 200 {
		t.Fatalf("回传 = %d", code)
	}
	svc, err := h.srv.ingest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ProcessDue(t.Context()); err != nil {
		t.Fatal(err)
	}

	var idents []identityView
	if code := h.do("GET", "/api/v1/identities?source=app", nil, &idents); code != 200 || len(idents) != 1 {
		t.Fatalf("身份列表 = %d %+v", code, idents)
	}
	identID := idents[0].ID

	// 绑定目的地以验证 GET /identities/{id} 内嵌 pushes。
	var dv destinationView
	h.do("POST", "/api/v1/destinations", map[string]any{"name": "hook", "kind": "webhook", "config": map[string]any{"url": probeSrv.URL}}, &dv)
	var bv bindingView
	h.do("POST", "/api/v1/bindings", map[string]any{"source_id": src.ID, "destination_id": dv.ID, "mode": store.ModePerIdentity}, &bv)

	// 1. 主动有效性检测（通过）。
	var probeRes probeIdentityResponse
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/probe", map[string]any{}, &probeRes); code != 200 || probeRes.Status != store.ProbeStatusValid || probeRes.CheckedAt.IsZero() {
		t.Fatalf("主动检测通过 = %d %+v", code, probeRes)
	}

	// 2. 主动有效性检测（失效）并验证总览、流向与来源链路中的 invalid 待处理项及 source_description。
	probeOK.Store(false)
	var invalidEvents atomic.Int32
	h.srv.Bus.Subscribe(func(e events.Event) {
		if e.Type == events.ValueInvalid && e.IdentityID == identID {
			invalidEvents.Add(1)
		}
	})
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/probe", map[string]any{}, &probeRes); code != 200 || probeRes.Status != store.ProbeStatusInvalid {
		t.Fatalf("主动检测失效 = %d %+v", code, probeRes)
	}
	if invalidEvents.Load() != 1 {
		t.Errorf("检测失效后应发布 value.invalid 事件，实际 = %d", invalidEvents.Load())
	}

	var fv flowView
	if code := h.do("GET", "/api/v1/flow", nil, &fv); code != 200 || fv.Attention.Invalid != 1 {
		t.Fatalf("flow 应包含 invalid 计数：%d %+v", code, fv.Attention)
	}
	foundInvalid := false
	for _, it := range fv.Items {
		if it.Kind == itemInvalid && it.IdentityID == identID {
			foundInvalid = true
			if it.SourceDescription != "打开测试应用首页刷新登录态" || it.Severity != severityAction {
				t.Errorf("invalid 条目缺少来源操作说明或严重度不对：%+v", it)
			}
		}
	}
	if !foundInvalid {
		t.Errorf("flow.Items 缺少 invalid 条目：%+v", fv.Items)
	}

	// 3. PATCH /identities/{id} 更新备注与边界校验。
	if code := h.do("PATCH", "/api/v1/identities/"+itoa(identID), map[string]any{}, nil); code != 400 {
		t.Errorf("缺少 note 应返回 400，实际 = %d", code)
	}
	if code := h.do("PATCH", "/api/v1/identities/"+itoa(identID), map[string]any{"note": strings.Repeat("备", 129)}, nil); code != 400 {
		t.Errorf("超过 128 字符应返回 400，实际 = %d", code)
	}
	var patched laneIdentity
	if code := h.do("PATCH", "/api/v1/identities/"+itoa(identID), map[string]any{"note": "  主力账号  "}, &patched); code != 200 || patched.Note != "主力账号" || len(patched.Pushes) != 1 {
		t.Fatalf("更新备注 = %d %+v", code, patched)
	}

	// GET /identities/{id} 与 /lane 应返回 note、probe 状态以及内嵌 pushes。
	var detail laneIdentity
	if code := h.do("GET", "/api/v1/identities/"+itoa(identID), nil, &detail); code != 200 || detail.Note != "主力账号" || detail.ProbeStatus != store.ProbeStatusInvalid || len(detail.Pushes) != 1 {
		t.Fatalf("身份详情 = %d %+v", code, detail)
	}
	var lane laneView
	if code := h.do("GET", "/api/v1/sources/"+itoa(src.ID)+"/lane", nil, &lane); code != 200 || len(lane.Identities) != 1 || lane.Identities[0].Note != "主力账号" || lane.Identities[0].ProbeStatus != store.ProbeStatusInvalid {
		t.Fatalf("来源链路身份字段 = %d %+v", code, lane)
	}

	// 4. POST /identities/{id}/review 批量审核通过与驳回。
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/review", map[string]string{"action": "invalid"}, nil); code != 400 {
		t.Errorf("非法 action = %d，期望 400", code)
	}
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/review", map[string]string{"action": "approve"}, nil); code != 409 {
		t.Errorf("无待审核版本时批量审核 = %d，期望 409", code)
	}

	// 切换人工审核并去掉探测，写入两个待审核字段。
	doc.Review = source.ReviewManual
	doc.Probe = nil
	if code := h.do("PUT", "/api/v1/sources/"+itoa(src.ID), doc, nil); code != 200 {
		t.Fatalf("切换人工审核 = %d", code)
	}
	if code := phone.do("POST", "/api/v1/sync", map[string]any{
		"source": "app",
		"fields": map[string]string{"token": "tok-second-999999", "uid": "u-beta"},
	}, nil, subscriptionHeader, subToken); code != 200 {
		t.Fatalf("回传待审核值 = %d", code)
	}
	// 无探测来源执行 probe 应返回 409。
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/probe", map[string]any{}, nil); code != 409 {
		t.Errorf("未配置探测的来源执行 probe = %d，期望 409", code)
	}

	var reviewEvents []events.Event
	var evMu sync.Mutex
	h.srv.Bus.Subscribe(func(e events.Event) {
		if e.Type == events.ValueUpdated || e.Type == events.ValueRejected {
			evMu.Lock()
			reviewEvents = append(reviewEvents, e)
			evMu.Unlock()
		}
	})
	var revOut map[string]any
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/review", map[string]string{"action": "approve"}, &revOut); code != 200 || revOut["ok"] != true || revOut["reviewed"] != float64(2) {
		t.Fatalf("批量通过 = %d %+v", code, revOut)
	}
	// 批量通过后 probe_status 应清空，且待审核归零。
	detail = laneIdentity{}
	if code := h.do("GET", "/api/v1/identities/"+itoa(identID), nil, &detail); code != 200 || detail.ProbeStatus != "" {
		t.Errorf("批量通过后应清空 probe 状态：%+v", detail)
	}
	evMu.Lock()
	if len(reviewEvents) != 1 || reviewEvents[0].Type != events.ValueUpdated || len(reviewEvents[0].Fields) != 2 {
		t.Errorf("批量通过应发布单条合并事件：%+v", reviewEvents)
	}
	evMu.Unlock()

	// 再回传一组待审核并批量驳回。
	if code := phone.do("POST", "/api/v1/sync", map[string]any{
		"source": "app",
		"fields": map[string]string{"token": "tok-third-888888", "uid": "u-gamma"},
	}, nil, subscriptionHeader, subToken); code != 200 {
		t.Fatalf("再次回传待审核值 = %d", code)
	}
	if code := h.do("POST", "/api/v1/identities/"+itoa(identID)+"/review", map[string]string{"action": "reject"}, &revOut); code != 200 || revOut["reviewed"] != float64(2) {
		t.Fatalf("批量驳回 = %d %+v", code, revOut)
	}

	// 5. DELETE /identities/{id} 删除身份及其关联数据。
	var delRes map[string]bool
	if code := h.do("DELETE", "/api/v1/identities/"+itoa(identID), nil, &delRes); code != 200 || !delRes["ok"] {
		t.Fatalf("删除身份 = %d %+v", code, delRes)
	}
	if code := h.do("GET", "/api/v1/identities/"+itoa(identID), nil, nil); code != 404 {
		t.Errorf("删除后查询身份 = %d，期望 404", code)
	}
	if code := h.do("DELETE", "/api/v1/identities/"+itoa(identID), nil, nil); code != 404 {
		t.Errorf("重复删除身份 = %d，期望 404", code)
	}
}

func TestDraftTestEndpointsAndValidationFixes(t *testing.T) {
	var mu sync.Mutex
	var gotDestSecret []string
	var gotNotifySecret []string

	destHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotDestSecret = append(gotDestSecret, r.Header.Get("X-Ferry-Signature"))
		mu.Unlock()
	}))
	defer destHook.Close()

	notifyHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotNotifySecret = append(gotNotifySecret, r.Header.Get("X-Ferry-Signature"))
		mu.Unlock()
	}))
	defer notifyHook.Close()

	h := ready(t)

	// 1. 目的地草稿测试：不入库即可先测连通。
	var res map[string]any
	if code := h.do("POST", "/api/v1/destinations/test", map[string]any{
		"name":   "草稿",
		"kind":   "webhook",
		"config": map[string]any{"url": destHook.URL, "secret": "draft-sec"},
	}, &res); code != 200 || res["ok"] != true {
		t.Fatalf("目的地草稿测试 = %d %+v", code, res)
	}
	var dests []destinationView
	h.do("GET", "/api/v1/destinations", nil, &dests)
	if len(dests) != 0 {
		t.Errorf("草稿测试不应保存目的地：%+v", dests)
	}

	// 保存带密钥的目的地后，草稿测试传入 id 且留空 secret 应复用已保存密钥（带签名头）。
	var savedDest destinationView
	h.do("POST", "/api/v1/destinations", map[string]any{
		"name":   "saved",
		"kind":   "webhook",
		"config": map[string]any{"url": destHook.URL, "secret": "stored-sec"},
	}, &savedDest)
	res = nil
	if code := h.do("POST", "/api/v1/destinations/test", map[string]any{
		"id":     savedDest.ID,
		"kind":   "webhook",
		"config": map[string]any{"url": destHook.URL},
	}, &res); code != 200 || res["ok"] != true {
		t.Fatalf("复用密钥测试目的地草稿 = %d %+v", code, res)
	}
	mu.Lock()
	if len(gotDestSecret) != 2 || gotDestSecret[1] == "" {
		t.Errorf("复用密钥测试目的地应携带签名头：%v", gotDestSecret)
	}
	mu.Unlock()

	// 2. 通知渠道草稿测试（/notify/channels/test 与 /channels/test）。
	res = nil
	if code := h.do("POST", "/api/v1/notify/channels/test", map[string]any{
		"name":   "草稿渠道",
		"kind":   "webhook",
		"config": map[string]any{"url": notifyHook.URL, "secret": "n-draft"},
	}, &res); code != 200 || res["ok"] != true {
		t.Fatalf("通知渠道草稿测试 = %d %+v", code, res)
	}
	var chans []channelView
	h.do("GET", "/api/v1/channels", nil, &chans)
	if len(chans) != 0 {
		t.Errorf("草稿测试不应保存通知渠道：%+v", chans)
	}

	var savedCh channelView
	h.do("POST", "/api/v1/channels", map[string]any{
		"name":   "saved-ch",
		"kind":   "webhook",
		"config": map[string]any{"url": notifyHook.URL, "secret": "stored-n-sec"},
	}, &savedCh)
	res = nil
	if code := h.do("POST", "/api/v1/notify/channels/test", map[string]any{
		"id":     savedCh.ID,
		"kind":   "webhook",
		"config": map[string]any{"url": notifyHook.URL},
	}, &res); code != 200 || res["ok"] != true {
		t.Fatalf("复用密钥测试通知渠道草稿 = %d %+v", code, res)
	}
	mu.Lock()
	if len(gotNotifySecret) != 2 || gotNotifySecret[1] == "" {
		t.Errorf("复用密钥测试通知渠道应携带签名头：%v", gotNotifySecret)
	}
	mu.Unlock()

	// 3. 更新渠道名称长度校验、通知规则 channel_ids 去重。
	if code := h.do("PUT", "/api/v1/channels/"+itoa(savedCh.ID), map[string]any{
		"name":   strings.Repeat("x", 65),
		"kind":   "webhook",
		"config": map[string]any{"url": notifyHook.URL},
	}, nil); code != 400 {
		t.Errorf("超长渠道名更新 = %d，期望 400", code)
	}
	var rule ruleView
	if code := h.do("POST", "/api/v1/notify-rules", map[string]any{
		"name":        "去重规则",
		"events":      []string{"push.failed", "push.failed"},
		"channel_ids": []uint{savedCh.ID, savedCh.ID},
	}, &rule); code != 201 || len(rule.ChannelIDs) != 1 || len(rule.Events) != 1 {
		t.Fatalf("重复 channel_ids 应自动去重并成功保存：%d %+v", code, rule)
	}

	// 4. Binding.Rename 拒绝重复目标变量名（两变量映到同名、或映到未改名的已有变量）。
	var src sourceView
	h.do("POST", "/api/v1/sources", ninebotDoc(t), &src)
	if code := h.do("POST", "/api/v1/bindings", map[string]any{
		"source_id":      src.ID,
		"destination_id": savedDest.ID,
		"mode":           store.ModeJoined,
		"rename":         map[string]string{"NINEBOT_AUTHORIZATION": "SAME_VAR", "NINEBOT_DEVICE_ID": "SAME_VAR"},
	}, nil); code != 400 {
		t.Errorf("两个输出重命名为相同目标名 = %d，期望 400", code)
	}
	if code := h.do("POST", "/api/v1/bindings", map[string]any{
		"source_id":      src.ID,
		"destination_id": savedDest.ID,
		"mode":           store.ModeJoined,
		"rename":         map[string]string{"NINEBOT_AUTHORIZATION": "NINEBOT_DEVICE_ID"},
	}, nil); code != 400 {
		t.Errorf("重命名撞上另一个未改名输出 = %d，期望 400", code)
	}

	// 5. 来源创建与更新接入 sourcecheck：阻断不兼容正则、泛域名、越界探测地址。
	badRegex := ninebotDoc(t)
	badRegex.Key = "bad_re"
	badRegex.Probe = nil
	badRegex.Matchers[0].Path = "(?i)^/api/sign"
	var badErr errorBody
	if code := h.do("POST", "/api/v1/sources", badRegex, &badErr); code != 400 || len(badErr.Problems) == 0 {
		t.Errorf("不兼容 JS 正则创建应返回 400 + problems：code=%d %+v", code, badErr)
	}
	broadHost := ninebotDoc(t)
	broadHost.Key = "broad"
	broadHost.Probe = nil
	broadHost.Matchers[0].Host = "*.com"
	badErr = errorBody{}
	if code := h.do("POST", "/api/v1/sources", broadHost, &badErr); code != 400 || len(badErr.Problems) == 0 {
		t.Errorf("泛域名创建应返回 400 + problems：code=%d %+v", code, badErr)
	}
	src.Doc.Matchers[0].Host = "*.github.io"
	src.Doc.Probe = nil
	badErr = errorBody{}
	if code := h.do("PUT", "/api/v1/sources/"+itoa(src.ID), src.Doc, &badErr); code != 400 || len(badErr.Problems) == 0 {
		t.Errorf("更新为泛域名应返回 400 + problems：code=%d %+v", code, badErr)
	}

	// 6. 订阅名称校验拒绝逗号/引号/换行，删除订阅同时清理 collecting 批次（/batches 不报 500）。
	var ep endpointView
	h.do("POST", "/api/v1/endpoints", map[string]string{"name": "lan", "base_url": h.ts.URL}, &ep)
	for _, badName := range []string{"bad,name", `bad"name`, "bad\nname"} {
		if code := h.do("POST", "/api/v1/subscriptions", map[string]any{
			"name": badName, "client": "surge", "endpoint_id": ep.ID, "all_sources": true,
		}, nil); code != 400 {
			t.Errorf("非法订阅名 %q = %d，期望 400", badName, code)
		}
	}
	var subView subscriptionView
	h.do("POST", "/api/v1/subscriptions", map[string]any{"name": "temp-phone", "client": "surge", "endpoint_id": ep.ID, "all_sources": true}, &subView)
	subTok := strings.Split(strings.TrimPrefix(subView.Links.SubscriptionURL, h.ts.URL+"/sub/"), "/")[0]
	phone := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	phone.do("POST", "/api/v1/sync", map[string]any{"source": "ninebot", "fields": map[string]string{"device_id": "DEV-OPEN"}}, nil, subscriptionHeader, subTok)
	if code := h.do("DELETE", "/api/v1/subscriptions/"+itoa(subView.ID), nil, nil); code != 200 {
		t.Fatalf("删除带收集批次的订阅 = %d", code)
	}
	var batches []batchView
	if code := h.do("GET", "/api/v1/batches", nil, &batches); code != 200 || len(batches) != 0 {
		t.Errorf("删除订阅后 /batches 应返回空 200：code=%d %+v", code, batches)
	}
}

func TestTrustedProxiesAndSubRateLimit(t *testing.T) {
	// 未配置 trusted_proxies：忽略 X-Forwarded-Proto 与 X-Forwarded-For。
	hUntrusted := ready(t)
	req, _ := http.NewRequest("POST", hUntrusted.ts.URL+"/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin","password":"password123"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "203.0.113.10")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(resp.Cookies()) == 0 || resp.Cookies()[0].Secure {
		t.Errorf("未信任反代时不应设置 Secure Cookie：%+v", resp.Cookies())
	}
	var logs []store.AuditLog
	hUntrusted.do("GET", "/api/v1/audit?limit=1", nil, &logs)
	if len(logs) == 0 || logs[0].IP == "203.0.113.10" {
		t.Errorf("未信任反代时不应采信 X-Forwarded-For：%+v", logs)
	}

	// 配置 trusted_proxies 包含本机回环：采信 X-Forwarded-Proto 与右起首个非受信任代理的 X-Forwarded-For。
	hTrusted := newHarness(t, Options{Config: &config.Config{TrustedProxies: []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8"}}})
	if code, _ := hTrusted.setup(map[string]any{"database": hTrusted.sqliteDB(), "admin": admin("password123")}); code != 200 {
		t.Fatalf("初始化 = %d", code)
	}
	req2, _ := http.NewRequest("POST", hTrusted.ts.URL+"/api/v1/auth/login", bytes.NewBufferString(`{"username":"admin","password":"password123"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.42, 10.0.0.5")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if len(resp2.Cookies()) == 0 || !resp2.Cookies()[0].Secure {
		t.Errorf("命中受信任代理且 X-Forwarded-Proto=https 时应设置 Secure Cookie：%+v", resp2.Cookies())
	}
	logs = nil
	hTrusted.do("GET", "/api/v1/audit?limit=1", nil, &logs)
	if len(logs) == 0 || logs[0].IP != "203.0.113.42" {
		t.Errorf("应取右起首个非受信任代理 IP 203.0.113.42，实际 = %+v", logs)
	}

	// /sub/{token}/{file} 应受 limitByIP 限流保护。
	var ep endpointView
	hTrusted.do("POST", "/api/v1/endpoints", map[string]string{"name": "lan", "base_url": hTrusted.ts.URL}, &ep)
	hTrusted.do("POST", "/api/v1/sources", ninebotDoc(t), nil)
	var sv subscriptionView
	hTrusted.do("POST", "/api/v1/subscriptions", map[string]any{"name": "iPhone", "client": "surge", "endpoint_id": ep.ID, "all_sources": true}, &sv)

	hTrusted.srv.phoneLimiter = newRateLimiter(2, time.Minute)
	for i := 0; i < 3; i++ {
		subReq, _ := http.NewRequest("GET", sv.Links.SubscriptionURL, nil)
		subReq.Header.Set("X-Forwarded-For", "203.0.113.88")
		r, err := http.DefaultClient.Do(subReq)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if i < 2 && r.StatusCode != 200 {
			t.Errorf("第 %d 次拉订阅文件 = %d，期望 200", i+1, r.StatusCode)
		}
		if i == 2 && r.StatusCode != 429 {
			t.Errorf("第 3 次拉订阅文件 = %d，期望 429", r.StatusCode)
		}
	}
}

func TestActivityFiltersProblemsPaginationAndDeletedBinding(t *testing.T) {
	h := ready(t)
	token := phoneSetup(t, h)
	phone := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	db := h.srv.store().DB

	var srcs []sourceSummary
	h.do("GET", "/api/v1/sources", nil, &srcs)
	srcID := srcs[0].ID

	var destA, destB destinationView
	h.do("POST", "/api/v1/destinations", map[string]any{"name": "目标甲", "kind": "webhook", "config": map[string]any{"url": "http://127.0.0.1:1/a"}}, &destA)
	h.do("POST", "/api/v1/destinations", map[string]any{"name": "目标乙", "kind": "webhook", "config": map[string]any{"url": "http://127.0.0.1:1/b"}}, &destB)
	var bindA, bindB bindingView
	h.do("POST", "/api/v1/bindings", map[string]any{"source_id": srcID, "destination_id": destA.ID, "mode": store.ModeJoined}, &bindA)
	h.do("POST", "/api/v1/bindings", map[string]any{"source_id": srcID, "destination_id": destB.ID, "mode": store.ModeJoined}, &bindB)

	phone.do("POST", "/api/v1/sync", map[string]any{"source": "ninebot", "fields": map[string]string{"device_id": "DEV-ACT"}}, nil, subscriptionHeader, token)

	baseTime := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	// 先插入 1 条较早的失败推送，再插入 250 条更新的成功推送，验证 result=problem 在 SQL 层下推过滤不会被掩盖。
	oldFail := store.PushJob{
		BindingID: bindA.ID, Status: store.PushFailed, Attempts: 5,
		NextAttemptAt: baseTime, Trigger: "manual", LastError: "连接拒绝", CreatedAt: baseTime,
	}
	if err := db.Create(&oldFail).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 250; i++ {
		at := baseTime.Add(time.Duration(i) * time.Second)
		if err := db.Create(&store.PushJob{
			BindingID: bindB.ID, Status: store.PushSuccess, Attempts: 1,
			NextAttemptAt: at, Trigger: "manual", Detail: "NINEBOT_DEVICE_ID", CreatedAt: at,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 造一条推送规则已被删除的历史推送任务。
	deletedBindJob := store.PushJob{
		BindingID: 99999, Status: store.PushSuccess, Attempts: 1,
		NextAttemptAt: baseTime.Add(300 * time.Second), Trigger: "manual", Detail: "X", CreatedAt: baseTime.Add(300 * time.Second),
	}
	if err := db.Create(&deletedBindJob).Error; err != nil {
		t.Fatal(err)
	}
	// 造一条通知审计记录。
	if err := db.Create(&store.AuditLog{
		Actor: "system", Action: "notify.push.failed", Target: "channel:Bark", Detail: "超时", At: baseTime.Add(310 * time.Second),
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. result=problem + type=push 应直接通过 SQL 查出 250 条成功记录之前的那条失败推送。
	var page activityPageView
	if code := h.do("GET", "/api/v1/activity?type=push&result=problem", nil, &page); code != 200 {
		t.Fatalf("activity problem = %d", code)
	}
	foundOldFail := false
	for _, it := range page.Items {
		if it.PushID == oldFail.ID {
			foundOldFail = true
		}
	}
	if !foundOldFail {
		t.Errorf("250 条成功推送之后，result=problem 仍应查出较早的失败推送（ID=%d），实际 = %+v", oldFail.ID, page.Items)
	}

	// 2. destination 筛选只返回目标甲的推送。
	page = activityPageView{}
	if code := h.do("GET", "/api/v1/activity?destination="+itoa(destA.ID), nil, &page); code != 200 || len(page.Items) == 0 {
		t.Fatalf("按目的地筛选 = %d %+v", code, page)
	}
	for _, it := range page.Items {
		if it.Kind != activityPush || it.DestinationID != destA.ID {
			t.Errorf("destination 筛选混进了其他记录：%+v", it)
		}
	}

	// 3. type=notify / type=ingest 筛选。
	page = activityPageView{}
	if code := h.do("GET", "/api/v1/activity?type=notify", nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].Kind != activityNotify {
		t.Fatalf("type=notify = %d %+v", code, page)
	}
	page = activityPageView{}
	if code := h.do("GET", "/api/v1/activity?type=ingest", nil, &page); code != 200 || len(page.Items) == 0 {
		t.Fatalf("type=ingest = %d %+v", code, page)
	}
	for _, it := range page.Items {
		if it.Kind != activitySync {
			t.Errorf("type=ingest 混进 %+v", it)
		}
	}
	if code := h.do("GET", "/api/v1/activity?type=bogus", nil, nil); code != 400 {
		t.Errorf("非法 type = %d，期望 400", code)
	}

	// 4. 已删推送规则的推送任务显示明确兜底文案，而不是空白 "推送到 "。
	page = activityPageView{}
	h.do("GET", "/api/v1/activity?type=push", nil, &page)
	foundFallback := false
	for _, it := range page.Items {
		if it.PushID == deletedBindJob.ID {
			foundFallback = true
			if it.Title == "推送到 " || !strings.Contains(it.Title, "已删除") {
				t.Errorf("已删规则推送标题不规范：%q", it.Title)
			}
		}
	}
	if !foundFallback {
		t.Errorf("未找到已删规则的推送任务")
	}

	// 5. 同时间戳分页边界测试：写入 65 条完全相同时间戳的推送，翻页不得漏条或重复。
	sameTS := time.Now().UTC().Add(10 * time.Second).Truncate(time.Second)
	sameIDs := map[uint]bool{}
	for i := 0; i < 65; i++ {
		j := store.PushJob{
			BindingID: bindA.ID, Status: store.PushSuccess, Attempts: 1,
			NextAttemptAt: sameTS, Trigger: "manual", Detail: fmt.Sprintf("VAR_%d", i), CreatedAt: sameTS,
		}
		if err := db.Create(&j).Error; err != nil {
			t.Fatal(err)
		}
		sameIDs[j.ID] = true
	}
	// 用较晚的 now 让同时间戳记录落在默认窗口内。
	h.srv.now = func() time.Time { return sameTS.Add(time.Minute) }

	seenSame := map[uint]int{}
	cursor := ""
	for pages := 0; pages < 5; pages++ {
		path := "/api/v1/activity?type=push&destination=" + itoa(destA.ID)
		if cursor != "" {
			path += "&before=" + url.QueryEscape(cursor)
		}
		page = activityPageView{}
		if code := h.do("GET", path, nil, &page); code != 200 {
			t.Fatalf("同时间戳分页第 %d 页 = %d", pages+1, code)
		}
		for _, it := range page.Items {
			if sameIDs[it.PushID] {
				seenSame[it.PushID]++
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(seenSame) != 65 {
		t.Errorf("同时间戳分页共取到 %d 条，期望 65 条", len(seenSame))
	}
	for id, cnt := range seenSame {
		if cnt != 1 {
			t.Errorf("同时间戳分页中推送 %d 出现 %d 次，期望 1 次", id, cnt)
		}
	}
}

func TestFlowAwaitingKeyLaneBatchesAndReadOnlyTokenConsistency(t *testing.T) {
	h := ready(t)
	sv, _, _ := sealedSetup(t, h)

	// 加密订阅下载订阅文件但尚未通过加密通道通信时，应归类为 awaiting_key 而非 never_connected。
	fileURL := strings.TrimPrefix(sv.Links.SubscriptionURL, h.ts.URL)
	phone := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	if code := phone.do("GET", fileURL, nil, nil); code != 200 {
		t.Fatalf("下载加密订阅文件 = %d", code)
	}

	var fv flowView
	if code := h.do("GET", "/api/v1/flow", nil, &fv); code != 200 {
		t.Fatalf("GET /flow = %d", code)
	}
	if fv.Attention.AwaitingKey != 1 || fv.Attention.NeverConnected != 0 {
		t.Errorf("已下载加密订阅未填密钥应为 awaiting_key=1, never_connected=0，实际 = %+v", fv.Attention)
	}
	foundAwaiting := false
	for _, it := range fv.Items {
		if it.Kind == itemAwaitingKey && it.SubscriptionID == sv.ID {
			foundAwaiting = true
		}
	}
	if !foundAwaiting {
		t.Errorf("flow.Items 缺少 awaiting_key 条目：%+v", fv.Items)
	}

	// 在来源上开启合并窗口并回传部分字段，验证 /lane 内嵌活跃 batches。
	var src sourceView
	h.do("GET", "/api/v1/sources/1", nil, &src)
	win := 300
	src.Doc.MergeWindow = &win
	h.do("PUT", "/api/v1/sources/1", src.Doc, nil)
	var plainSub subscriptionView
	h.do("POST", "/api/v1/subscriptions", map[string]any{
		"name": "plain-phone", "client": "surge", "endpoint_id": sv.EndpointID, "all_sources": true,
	}, &plainSub)
	plainTok := strings.Split(strings.TrimPrefix(plainSub.Links.SubscriptionURL, h.ts.URL+"/sub/"), "/")[0]
	phone.do("POST", "/api/v1/sync", map[string]any{"source": "ninebot", "fields": map[string]string{"device_id": "DEV-WAIT"}}, nil, subscriptionHeader, plainTok)

	var lane laneView
	if code := h.do("GET", "/api/v1/sources/1/lane", nil, &lane); code != 200 || len(lane.Batches) != 1 || lane.Batches[0].Status != store.BatchCollecting {
		t.Fatalf("来源链路应内嵌活跃批次：code=%d batches=%+v", code, lane.Batches)
	}

	// 只读 API 令牌权限一致性：放行脱敏后的 GET /destinations、/bindings、/pushes、/subscriptions，且绝不泄露密钥或明文订阅令牌。
	h.do("POST", "/api/v1/destinations", map[string]any{
		"name": "dest-ro", "kind": "webhook", "config": map[string]any{"url": "https://example.com/hook", "secret": "top-secret"},
	}, nil)
	var tok createdToken
	h.do("POST", "/api/v1/tokens", map[string]string{"name": "ro-check"}, &tok)
	bearer := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	hdrs := []string{"Authorization", "Bearer " + tok.Token}

	var roDests []destinationView
	if code := bearer.do("GET", "/api/v1/destinations", nil, &roDests, hdrs...); code != 200 || len(roDests) != 1 || roDests[0].Config.Secret != "" {
		t.Errorf("只读令牌查目的地 = %d %+v", code, roDests)
	}
	if code := bearer.do("GET", "/api/v1/bindings", nil, nil, hdrs...); code != 200 {
		t.Errorf("只读令牌查推送规则 = %d", code)
	}
	if code := bearer.do("GET", "/api/v1/pushes", nil, nil, hdrs...); code != 200 {
		t.Errorf("只读令牌查推送记录 = %d", code)
	}
	var roSubs []subscriptionView
	if code := bearer.do("GET", "/api/v1/subscriptions", nil, &roSubs, hdrs...); code != 200 || len(roSubs) == 0 {
		t.Fatalf("只读令牌查订阅 = %d %+v", code, roSubs)
	}
	for _, s := range roSubs {
		if s.Links.SubscriptionURL != "" || s.Links.InstallURL != "" {
			t.Errorf("只读令牌不应获取含明文订阅令牌的链接：%+v", s.Links)
		}
	}
	if code := bearer.do("GET", "/api/v1/subscriptions/"+itoa(sv.ID), nil, nil, hdrs...); code != 403 {
		t.Errorf("只读令牌查单条订阅详情应返回 403，实际 = %d", code)
	}
}

func TestWorkerLifecycleWakeSessionAndRepoUpdate(t *testing.T) {
	// 1. Server.Wait 等待在途通知发送完成。
	started := make(chan struct{})
	release := make(chan struct{})
	slowHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
	}))
	defer slowHook.Close()

	h := ready(t)
	var ch channelView
	h.do("POST", "/api/v1/channels", map[string]any{"name": "slow", "kind": "webhook", "config": map[string]string{"url": slowHook.URL}}, &ch)
	h.do("POST", "/api/v1/notify-rules", map[string]any{"name": "r", "events": []string{events.RepoUpdateAvailable}, "channel_ids": []uint{ch.ID}}, nil)

	h.srv.Bus.Publish(events.Event{Type: events.RepoUpdateAvailable, Subject: "官方仓库", Detail: "有新版本"})
	<-started

	shortCtx, shortCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer shortCancel()
	// 先验证在途通知未结束时 Wait 阻塞到 ctx 超时（这里不传主 baseCtx 触发取消，使用独立 notify.Wait 语义后立即释放）。
	waitDone := make(chan error, 1)
	go func() { waitDone <- h.srv.Wait(context.Background()) }()
	select {
	case <-waitDone:
		t.Fatal("通知尚未返回时 Server.Wait 不应提前结束")
	case <-shortCtx.Done():
	}
	close(release)
	if err := <-waitDone; err != nil {
		t.Errorf("释放通知后 Server.Wait 应正常返回 nil，实际 = %v", err)
	}

	// 2. cleanupSessions 仅删除过期会话。
	db := h.srv.store().DB
	var u store.User
	db.First(&u)
	now := time.Now()
	db.Create(&store.Session{ID: "expired-sess", UserID: u.ID, ExpiresAt: now.Add(-time.Hour), LastSeenAt: now.Add(-2 * time.Hour)})
	db.Create(&store.Session{ID: "active-sess", UserID: u.ID, ExpiresAt: now.Add(time.Hour), LastSeenAt: now})
	if n, err := h.srv.cleanupSessions(t.Context()); err != nil || n != 1 {
		t.Fatalf("cleanupSessions = %d, %v", n, err)
	}
	var alive int64
	db.Model(&store.Session{}).Where("id = ?", "active-sess").Count(&alive)
	if alive != 1 {
		t.Errorf("未过期会话不应被清理")
	}

	// 3. checkRepoUpdates 基于 ETag 检查更新、发布 repo.update_available 且不自动覆盖本地来源；
	// 手工粘贴 JSON 覆盖该来源时清除陈旧的 OriginRepoID / OriginVersion。
	ver := 1
	etag := `"etag-one"`
	doc := ninebotDoc(t)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			curDoc := doc
			if ver > 1 {
				curDoc.Description = "远端新版说明"
			}
			envBytes, _ := source.MarshalEnvelope(curDoc, source.Meta{Version: ver})
			sum := sha256.Sum256(envBytes)
			w.Header().Set("ETag", etag)
			_ = json.NewEncoder(w).Encode(sourcecheck.HubIndex{
				Format: 1,
				Sources: []sourcecheck.HubIndexItem{{
					Key: curDoc.Key, Name: curDoc.Name, Version: ver,
					Path: "sources/ninebot/source.json", SHA256: hex.EncodeToString(sum[:]),
				}},
			})
			return
		}
		if r.URL.Path == "/sources/ninebot/source.json" {
			envBytes, _ := source.MarshalEnvelope(doc, source.Meta{Version: ver})
			_, _ = w.Write(envBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer hub.Close()

	var customRepo repoView
	if code := h.do("POST", "/api/v1/repos", map[string]any{"name": "测试仓", "url": hub.URL + "/index.json"}, &customRepo); code != 201 {
		t.Fatalf("创建测试仓 = %d", code)
	}
	var item repoItemView
	h.do("GET", "/api/v1/repos/"+itoa(customRepo.ID)+"/items/ninebot", nil, &item)
	repoID := customRepo.ID
	var applyOut importApplyOutput
	h.do("POST", "/api/v1/sources/import", importApplyInput{
		Items: []importApplyItem{{
			Meta:   source.Meta{Version: 1},
			Source: *item.Source,
			Origin: &source.Origin{RepoID: &repoID, RepoURL: customRepo.URL, Path: item.Path, Version: 1},
		}},
	}, &applyOut)
	srcID := applyOut.Results[0].Source.ID

	var updateEvents atomic.Int32
	h.srv.Bus.Subscribe(func(e events.Event) {
		if e.Type == events.RepoUpdateAvailable && e.SourceID == srcID {
			updateEvents.Add(1)
		}
	})
	// ETag 未变时返回 304，不触发更新事件。
	if err := h.srv.checkRepoUpdates(t.Context()); err != nil {
		t.Fatal(err)
	}
	if updateEvents.Load() != 0 {
		t.Errorf("304 时不应发布更新事件")
	}

	// 远端升级版本并更换 ETag，应发布 1 次 repo.update_available，且本地描述不被覆盖，总览出现 repo_update。
	ver = 2
	etag = `"etag-two"`
	if err := h.srv.checkRepoUpdates(t.Context()); err != nil {
		t.Fatal(err)
	}
	if updateEvents.Load() != 1 {
		t.Errorf("远端新版本应发布 1 次更新事件，实际 = %d", updateEvents.Load())
	}
	// 再次检查同一版本不重复告警。
	if err := h.srv.checkRepoUpdates(t.Context()); err != nil {
		t.Fatal(err)
	}
	if updateEvents.Load() != 1 {
		t.Errorf("相同版本不应重复发布更新事件，实际 = %d", updateEvents.Load())
	}
	var localSrc sourceView
	h.do("GET", "/api/v1/sources/"+itoa(srcID), nil, &localSrc)
	if localSrc.Description == "远端新版说明" {
		t.Error("后台更新检查绝不能自动覆盖本地来源")
	}
	var fv flowView
	h.do("GET", "/api/v1/flow", nil, &fv)
	if fv.Attention.RepoUpdate != 1 {
		t.Errorf("总览应包含 1 条 repo_update，实际 = %+v", fv.Attention)
	}

	// 手工粘贴 JSON 覆盖导入（不带 origin）后，清除陈旧的 OriginRepoID / OriginVersion。
	manualDoc := localSrc.Doc
	manualDoc.Description = "手工粘贴覆盖"
	var manualApply importApplyOutput
	if code := h.do("POST", "/api/v1/sources/import", importApplyInput{
		Items: []importApplyItem{{
			Meta:     source.Meta{Version: 1},
			Source:   manualDoc,
			Conflict: conflictOverwrite,
		}},
	}, &manualApply); code != 200 || manualApply.Succeeded != 1 {
		t.Fatalf("手工覆盖导入 = %d %+v", code, manualApply)
	}
	localSrc = sourceView{}
	h.do("GET", "/api/v1/sources/"+itoa(srcID), nil, &localSrc)
	if localSrc.Origin != nil {
		t.Errorf("手工覆盖导入后应清除仓库出处与版本号，实际 = %+v", localSrc.Origin)
	}

	// 4. checkMitm 跳过从未下载文件且从未连通的订阅。
	var mitmEvents atomic.Int32
	h.srv.Bus.Subscribe(func(e events.Event) {
		if e.Type == events.MitmChanged {
			mitmEvents.Add(1)
		}
	})
	var ep endpointView
	h.do("POST", "/api/v1/endpoints", map[string]string{"name": "lan2", "base_url": h.ts.URL}, &ep)
	h.do("POST", "/api/v1/subscriptions", map[string]any{"name": "never-installed", "client": "surge", "endpoint_id": ep.ID, "all_sources": true}, nil)
	extra := ninebotDoc(t)
	extra.Key, extra.Name, extra.Probe = "extra", "额外来源", nil
	extra.Matchers[0].Host, extra.Matchers[1].Host = "extra.example.com", "extra.example.com"
	h.do("POST", "/api/v1/sources", extra, nil)
	if mitmEvents.Load() != 0 {
		t.Errorf("从未安装的订阅不应触发 mitm_changed 通知，实际 = %d", mitmEvents.Load())
	}

	// 5. RunWorkers 通过 batchWakeCh 与 pushWakeCh 串联即时执行（远快于 5s 定时周期）。
	pushHit := make(chan struct{}, 1)
	fastHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case pushHit <- struct{}{}:
		default:
		}
	}))
	defer fastHook.Close()

	probeHit := make(chan struct{}, 1)
	fastProbe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case probeHit <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer fastProbe.Close()
	fpURL, _ := url.Parse(fastProbe.URL)

	zero := 0
	wakeDoc := source.Doc{
		Key:         "wake_src",
		Name:        "即时唤醒测试",
		MergeWindow: &zero,
		Notify:      source.NotifyAlways,
		Review:      source.ReviewAuto,
		Matchers:    []source.MatcherDoc{{Name: "api", Host: fpURL.Hostname()}},
		Fields:      []source.FieldDoc{{Key: "token", In: "header", Path: "Authorization", Type: source.TypeText}},
		Outputs:     []source.OutputDoc{{Name: "WAKE_TOKEN", Template: "{{.token}}"}},
		Probe:       &probe.Spec{URL: fastProbe.URL + "/ok", Expect: "status == 200 && json.code == 0"},
	}
	var wakeSrc sourceView
	if code := h.do("POST", "/api/v1/sources", wakeDoc, &wakeSrc); code != 201 {
		t.Fatalf("创建唤醒测试来源 = %d", code)
	}

	var fastDest destinationView
	h.do("POST", "/api/v1/destinations", map[string]any{"name": "fast", "kind": "webhook", "config": map[string]any{"url": fastHook.URL}}, &fastDest)
	var fastBind bindingView
	h.do("POST", "/api/v1/bindings", map[string]any{"source_id": wakeSrc.ID, "destination_id": fastDest.ID, "mode": store.ModeJoined}, &fastBind)

	workerCtx, stopWorkers := context.WithCancel(context.Background())
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		h.srv.RunWorkers(workerCtx)
	}()
	defer func() {
		stopWorkers()
		<-workerDone
	}()

	var sub2 subscriptionView
	h.do("POST", "/api/v1/subscriptions", map[string]any{"name": "wake-phone", "client": "surge", "endpoint_id": ep.ID, "all_sources": true}, &sub2)
	tok2 := strings.Split(strings.TrimPrefix(sub2.Links.SubscriptionURL, h.ts.URL+"/sub/"), "/")[0]
	phone := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}
	if code := phone.do("POST", "/api/v1/sync", map[string]any{"source": "wake_src", "fields": map[string]string{"token": "WAKE-VALUE-01"}}, nil, subscriptionHeader, tok2); code != 200 {
		t.Fatalf("回传唤醒测试来源 = %d", code)
	}

	select {
	case <-probeHit:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("RunWorkers 应通过 batchWakeCh 即时执行探测批次，而非等待 5 秒轮询")
	}
	select {
	case <-pushHit:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("RunWorkers 应通过 pushWakeCh 即时执行推送，而非等待 5 秒轮询")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }
func (failingReader) Close() error             { return nil }

func TestSealedReadErrorVsMaxBytes(t *testing.T) {
	h := ready(t)

	// 非 MaxBytesError 的读取错误（如客户端断连）不应误报 413。
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sealed", failingReader{})
	rec := httptest.NewRecorder()
	h.srv.handleSealed(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("正文读取失败应返回 400，实际 = %d", rec.Code)
	}

	// 超过 maxBodyBytes 仍返回 413。
	bigReq := httptest.NewRequest(http.MethodPost, "/api/v1/sealed", io.NopCloser(bytes.NewReader(make([]byte, maxBodyBytes+16))))
	bigRec := httptest.NewRecorder()
	h.srv.handleSealed(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("超大正文应返回 413，实际 = %d", bigRec.Code)
	}
}
