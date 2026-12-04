package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lonelyman0108/ferry/internal/source"
	"github.com/lonelyman0108/ferry/internal/store"
)

func TestHistoricalSealedVersionsStayMasked(t *testing.T) {
	h := ready(t)
	subToken := phoneSetup(t, h)
	phone := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}

	var src sourceView
	if code := h.do("GET", "/api/v1/sources/1", nil, &src); code != 200 {
		t.Fatalf("读取来源 = %d", code)
	}

	// 先在自动生效模式下写入一个敏感值，作为当前版本。
	secretCurrent := testJWT(time.Now().Add(48 * time.Hour))
	if code := phone.do("POST", "/api/v1/sync", map[string]any{
		"source": "ninebot",
		"fields": map[string]string{"authorization": secretCurrent, "device_id": "DEV-MASK-01"},
	}, nil, subscriptionHeader, subToken); code != 200 {
		t.Fatalf("首次回传 = %d", code)
	}

	// 切换为人工审核，再回传一个新的敏感值，产生待审核的加密历史版本（出现在总览与来源详情的待处理条目中）。
	src.Doc.Review = source.ReviewManual
	if code := h.do("PUT", "/api/v1/sources/"+itoa(src.ID), src.Doc, &src); code != 200 {
		t.Fatalf("切换人工审核 = %d", code)
	}
	secretPending := testJWT(time.Now().Add(72 * time.Hour))
	if code := phone.do("POST", "/api/v1/sync", map[string]any{
		"source": "ninebot",
		"fields": map[string]string{"authorization": secretPending},
	}, nil, subscriptionHeader, subToken); code != 200 {
		t.Fatalf("二次回传 = %d", code)
	}

	var idents []identityView
	if code := h.do("GET", "/api/v1/identities?source=ninebot", nil, &idents); code != 200 || len(idents) != 1 {
		t.Fatalf("身份列表 = %d %+v", code, idents)
	}
	identID := idents[0].ID

	// 创建只读 API 令牌，同时验证管理员会话与只读令牌两条读取路径。
	var apiTok createdToken
	if code := h.do("POST", "/api/v1/tokens", map[string]string{"name": "readonly"}, &apiTok); code != 201 {
		t.Fatalf("创建令牌 = %d", code)
	}
	bearer := &harness{t: t, srv: h.srv, ts: h.ts, client: http.DefaultClient}

	// 关闭 authorization 的 sensitive 标记：历史上已加密存储的版本仍须保持打码。
	for i := range src.Doc.Fields {
		if src.Doc.Fields[i].Key == "authorization" {
			src.Doc.Fields[i].Sensitive = false
		}
	}
	if code := h.do("PUT", "/api/v1/sources/"+itoa(src.ID), src.Doc, &src); code != 200 {
		t.Fatalf("关闭敏感标记 = %d", code)
	}

	checkNoPlaintext := func(label string, caller *harness, headers ...string) {
		t.Helper()

		var ov overviewView
		if code := caller.do("GET", "/api/v1/overview", nil, &ov, headers...); code != 200 {
			t.Fatalf("%s GET /overview = %d", label, code)
		}
		foundPending := false
		for _, it := range ov.Items {
			if it.Kind == itemPendingReview && it.Field == "authorization" {
				foundPending = true
				if !it.Masked || strings.Contains(it.Value, secretPending[8:24]) {
					t.Errorf("%s /overview 待审核加密版本未打码：%+v", label, it)
				}
			}
		}
		if !foundPending {
			t.Errorf("%s /overview 缺少待审核条目：%+v", label, ov.Items)
		}

		var lane laneView
		if code := caller.do("GET", "/api/v1/sources/"+itoa(src.ID)+"/lane", nil, &lane, headers...); code != 200 {
			t.Fatalf("%s GET /sources/lane = %d", label, code)
		}
		if len(lane.Identities) != 1 {
			t.Fatalf("%s lane 身份数 = %d", label, len(lane.Identities))
		}
		checkedCurrent := false
		for _, f := range lane.Identities[0].Fields {
			if f.Key == "authorization" && f.Current != nil {
				checkedCurrent = true
				if !f.Current.Masked || strings.Contains(f.Current.Value, secretCurrent[8:24]) {
					t.Errorf("%s /lane 当前加密版本未打码：%+v", label, f.Current)
				}
			}
		}
		if !checkedCurrent {
			t.Errorf("%s /lane 未找到 authorization 当前值", label)
		}
		for _, it := range lane.Items {
			if it.Kind == itemPendingReview && it.Field == "authorization" {
				if !it.Masked || strings.Contains(it.Value, secretPending[8:24]) {
					t.Errorf("%s /lane 待审核加密版本未打码：%+v", label, it)
				}
			}
		}

		var vs []versionView
		if code := caller.do("GET", "/api/v1/identities/"+itoa(identID)+"/versions?field=authorization", nil, &vs, headers...); code != 200 {
			t.Fatalf("%s GET /identities/versions = %d", label, code)
		}
		if len(vs) != 2 {
			t.Fatalf("%s 历史版本数 = %d，期望 2", label, len(vs))
		}
		for _, v := range vs {
			if !v.Masked || strings.Contains(v.Value, secretCurrent[8:24]) || strings.Contains(v.Value, secretPending[8:24]) {
				t.Errorf("%s /versions 历史加密版本泄露明文：%+v", label, v)
			}
		}
	}

	checkNoPlaintext("管理员会话", h)
	checkNoPlaintext("只读令牌", bearer, "Authorization", "Bearer "+apiTok.Token)

	// 查出 authorization 的字段 ID，随后在来源定义中删除该字段。
	db := h.srv.store().DB
	var authField store.Field
	if err := db.Where("source_id = ?", src.ID).Where(map[string]any{"key": "authorization"}).First(&authField).Error; err != nil {
		t.Fatal(err)
	}
	keptFields := make([]source.FieldDoc, 0, len(src.Doc.Fields))
	for _, f := range src.Doc.Fields {
		if f.Key != "authorization" {
			keptFields = append(keptFields, f)
		}
	}
	keptOutputs := make([]source.OutputDoc, 0, len(src.Doc.Outputs))
	for _, o := range src.Doc.Outputs {
		if !strings.Contains(o.Template, "authorization") {
			keptOutputs = append(keptOutputs, o)
		}
	}
	src.Doc.Fields = keptFields
	src.Doc.Outputs = keptOutputs
	if code := h.do("PUT", "/api/v1/sources/"+itoa(src.ID), src.Doc, &src); code != 200 {
		t.Fatalf("删除字段 = %d", code)
	}

	// 被删字段关联的版本须在同一事务内一并清除，不留孤立密文记录。
	var orphanCount int64
	if err := db.Model(&store.Version{}).Where("field_id = ?", authField.ID).Count(&orphanCount).Error; err != nil {
		t.Fatal(err)
	}
	if orphanCount != 0 {
		t.Errorf("删除字段后仍残留 %d 条版本记录，期望 0", orphanCount)
	}

	for _, tc := range []struct {
		label   string
		caller  *harness
		headers []string
	}{
		{"管理员会话", h, nil},
		{"只读令牌", bearer, []string{"Authorization", "Bearer " + apiTok.Token}},
	} {
		var ov overviewView
		if code := tc.caller.do("GET", "/api/v1/overview", nil, &ov, tc.headers...); code != 200 {
			t.Fatalf("%s 删除字段后 /overview = %d", tc.label, code)
		}
		for _, it := range ov.Items {
			if strings.Contains(it.Value, secretCurrent[8:24]) || strings.Contains(it.Value, secretPending[8:24]) {
				t.Errorf("%s 删除字段后 /overview 泄露明文：%+v", tc.label, it)
			}
		}

		var lane laneView
		if code := tc.caller.do("GET", "/api/v1/sources/"+itoa(src.ID)+"/lane", nil, &lane, tc.headers...); code != 200 {
			t.Fatalf("%s 删除字段后 /lane = %d", tc.label, code)
		}
		for _, it := range lane.Items {
			if strings.Contains(it.Value, secretCurrent[8:24]) || strings.Contains(it.Value, secretPending[8:24]) {
				t.Errorf("%s 删除字段后 /lane 泄露明文：%+v", tc.label, it)
			}
		}

		var vs []versionView
		if code := tc.caller.do("GET", "/api/v1/identities/"+itoa(identID)+"/versions", nil, &vs, tc.headers...); code != 200 {
			t.Fatalf("%s 删除字段后 /versions = %d", tc.label, code)
		}
		if len(vs) != 1 || vs[0].Field != "device_id" {
			t.Errorf("%s 删除字段后应只剩 device_id 版本：%+v", tc.label, vs)
		}
	}

	// 纵深防御：即使数据库中存在字段已被移除的孤立加密版本，viewVersion 仍须按 v.Sealed 强制打码。
	box, err := h.srv.box()
	if err != nil {
		t.Fatal(err)
	}
	const ghostFieldID uint = 99999
	const ghostSecret = "ghost-secret-token-value-123456"
	sealedVal, err := box.Seal([]byte(ghostSecret), []byte("fields/99999/value"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ghostVer := store.Version{
		BatchID: 1, SourceID: src.ID, FieldID: ghostFieldID, IdentityID: &identID,
		Value: sealedVal, Sealed: true, ValueHash: "ghost-hash",
		Status: store.VersionValid, SeenCount: 1, LastSeenAt: now, CreatedAt: now,
	}
	if err := db.Create(&ghostVer).Error; err != nil {
		t.Fatal(err)
	}
	var vs []versionView
	if code := bearer.do("GET", "/api/v1/identities/"+itoa(identID)+"/versions", nil, &vs, "Authorization", "Bearer "+apiTok.Token); code != 200 {
		t.Fatalf("孤立加密版本 /versions = %d", code)
	}
	foundGhost := false
	for _, v := range vs {
		if v.ID == ghostVer.ID {
			foundGhost = true
			if !v.Masked || strings.Contains(v.Value, "secret-token") {
				t.Errorf("孤立加密版本未强制打码：%+v", v)
			}
		}
	}
	if !foundGhost {
		t.Errorf("未返回孤立版本用于断言：%+v", vs)
	}
}
