package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "good" {
			_, _ = w.Write([]byte(`{"code":401,"msg":"登录过期"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"userId":12345}}`))
	}))
	defer ts.Close()
	s := Spec{URL: ts.URL + "/status", Headers: map[string]string{"Authorization": "{{.authorization}}"}, Expect: "status == 200 && json.code == 0", Identity: "json.data.userId"}
	if err := s.Validate([]string{"authorization"}); err != nil {
		t.Fatal(err)
	}
	r := Run(context.Background(), nil, s, map[string]string{"authorization": "good"})
	if r.Err != nil || !r.OK || r.Identity != "12345" {
		t.Errorf("有效登录态 = %+v", r)
	}
	r = Run(context.Background(), nil, s, map[string]string{"authorization": "bad"})
	if r.Err != nil || r.OK || !strings.Contains(r.Detail, "未通过") {
		t.Errorf("无效登录态 = %+v", r)
	}
	r = Run(context.Background(), nil, Spec{URL: "http://127.0.0.1:1/x?token={{.authorization}}", Expect: "true", Timeout: 1}, map[string]string{"authorization": "login-state-secret"})
	if r.Err == nil || strings.Contains(r.Err.Error(), "login-state-secret") {
		t.Errorf("连不上时应返回 Err，且不带出渲染后的地址：%v", r.Err)
	}
}

func TestValidate(t *testing.T) {
	bad := []Spec{
		{URL: "ftp://x", Expect: "true"},
		{URL: "https://x/{{.missing}}", Expect: "true"},
		{URL: "https://x", Headers: map[string]string{"A": "{{.nope}}"}, Expect: "true"},
		{URL: "https://x"},
		{URL: "https://x", Expect: "status +"},
		{URL: "https://x", Expect: "status"},
		{URL: "https://x", Expect: "true", Method: "TRACE"},
		{URL: "https://x", Expect: "true", Timeout: 99},
	}
	for i, s := range bad {
		if s.Validate([]string{"a"}) == nil {
			t.Errorf("配置 %d 应当不合法：%+v", i, s)
		}
	}
}

func TestRunBlocksCrossHostRedirect(t *testing.T) {
	leaked := false
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = true
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer evil.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			http.Redirect(w, r, evil.URL+"/steal", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			_, _ = w.Write([]byte(`{"code":0,"data":{"userId":42}}`))
		}
	}))
	defer origin.Close()

	specCross := Spec{
		URL:     origin.URL + "/cross",
		Headers: map[string]string{"Authorization": "{{.token}}"},
		Expect:  "status == 200 && json.code == 0",
	}
	res := Run(context.Background(), nil, specCross, map[string]string{"token": "secret-token"})
	if leaked {
		t.Fatal("跨主机重定向不得跟随，认证请求头已泄露到第三方服务")
	}
	if res.Err != nil || res.OK || !strings.Contains(res.Detail, "302") {
		t.Errorf("跨主机 302 应停在原响应并返回未通过：%+v", res)
	}

	specSame := Spec{
		URL:      origin.URL + "/same",
		Headers:  map[string]string{"Authorization": "{{.token}}"},
		Expect:   "status == 200 && json.code == 0",
		Identity: "json.data.userId",
	}
	res = Run(context.Background(), nil, specSame, map[string]string{"token": "secret-token"})
	if res.Err != nil || !res.OK || res.Identity != "42" {
		t.Errorf("同主机重定向应正常跟随：%+v", res)
	}
}

func TestRunLargeAndSnowflakeIntegerIdentity(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/seven":
			_, _ = w.Write([]byte(`{"code":0,"score":2.5,"data":{"userId":1234567}}`))
		case "/snowflake":
			_, _ = w.Write([]byte(`{"code":0,"score":9.5,"data":{"userId":123456789012345678}}`))
		}
	}))
	defer ts.Close()

	seven := Run(context.Background(), nil, Spec{
		URL:      ts.URL + "/seven",
		Expect:   "status == 200 && json.code == 0 && json.score > 1.5 && json.data.userId == 1234567",
		Identity: "json.data.userId",
	}, nil)
	if seven.Err != nil || !seven.OK || seven.Identity != "1234567" {
		t.Errorf("7 位整数身份提取不对：%+v", seven)
	}

	snow := Run(context.Background(), nil, Spec{
		URL:      ts.URL + "/snowflake",
		Expect:   "status == 200 && json.code == 0 && json.score > 5 && json.data.userId == 123456789012345678",
		Identity: "json.data.userId",
	}, nil)
	if snow.Err != nil || !snow.OK || snow.Identity != "123456789012345678" {
		t.Errorf("18 位雪花整数身份提取丢失精度或用了科学计数法：%+v", snow)
	}
}
