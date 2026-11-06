package panel

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// qqbotProxy：未配置后端时返回 501（而不是把请求发到空地址）。
func TestQQBotProxyNotConfigured(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k"})
	rec := httptest.NewRecorder()
	p.qqbotState(rec, httptest.NewRequest("GET", "/panel/api/qqbot/state", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501", rec.Code)
	}
}

// qqbotProxy：转发路径、方法、Authorization 与 body，并原样回传状态码和响应体。
func TestQQBotProxyForwards(t *testing.T) {
	type captured struct {
		method, path, auth, body string
	}
	var got captured
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = captured{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
			body:   string(b),
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot) // 非 200 也要原样透传
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer backend.Close()

	p := New(Config{
		Version: "test", APIKey: "k",
		QQBotAdminURL:   backend.URL + "/", // 末尾斜杠应被裁掉
		QQBotAdminToken: "secret-token",
	})
	rec := httptest.NewRecorder()
	p.qqbotConfig(rec, httptest.NewRequest("POST", "/panel/api/qqbot/config", strings.NewReader(`{"persona":"x"}`)))

	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want 418（应原样透传）", rec.Code)
	}
	if got.method != "POST" {
		t.Errorf("method = %s, want POST", got.method)
	}
	if got.path != "/admin/api/config" {
		t.Errorf("path = %s, want /admin/api/config", got.path)
	}
	if got.auth != "Bearer secret-token" {
		t.Errorf("Authorization = %q, want Bearer secret-token", got.auth)
	}
	if got.body != `{"persona":"x"}` {
		t.Errorf("body 应透传，得到 %q", got.body)
	}
	if body := rec.Body.String(); body != `{"ok":true}` {
		t.Errorf("响应体应透传，得到 %q", body)
	}
}

// 未配置 token 时不应注入 Authorization 头（回环放行场景）。
func TestQQBotProxyNoToken(t *testing.T) {
	var auth string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer backend.Close()

	p := New(Config{Version: "test", APIKey: "k", QQBotAdminURL: backend.URL})
	rec := httptest.NewRecorder()
	p.qqbotState(rec, httptest.NewRequest("GET", "/panel/api/qqbot/state", nil))
	if auth != "" {
		t.Errorf("token 为空时不该带 Authorization，得到 %q", auth)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

// 后端不可达 → 502，且错误信息里带出配置的地址（便于排查）。
func TestQQBotProxyBackendDown(t *testing.T) {
	p := New(Config{
		Version: "test", APIKey: "k",
		QQBotAdminURL: "http://127.0.0.1:1", // 必然连不上
	})
	rec := httptest.NewRecorder()
	p.qqbotForget(rec, httptest.NewRequest("POST", "/panel/api/qqbot/forget", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "127.0.0.1:1") {
		t.Errorf("错误信息应带出后端地址，得到 %s", rec.Body.String())
	}
}

// 三个入口各自转发到正确的 admin 路径。
func TestQQBotRoutePaths(t *testing.T) {
	cases := []struct {
		name string
		call func(p *Panel, w http.ResponseWriter, r *http.Request)
		want string
	}{
		{"state", (*Panel).qqbotState, "/admin/api/state"},
		{"config", (*Panel).qqbotConfig, "/admin/api/config"},
		{"forget", (*Panel).qqbotForget, "/admin/api/memory/forget"},
	}
	for _, c := range cases {
		var path string
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			_, _ = w.Write([]byte(`{}`))
		}))
		p := New(Config{Version: "test", APIKey: "k", QQBotAdminURL: backend.URL})
		rec := httptest.NewRecorder()
		method := "GET"
		if c.name != "state" {
			method = "POST"
		}
		c.call(p, rec, httptest.NewRequest(method, "/x", strings.NewReader(`{}`)))
		if path != c.want {
			t.Errorf("%s: path = %s, want %s", c.name, path, c.want)
		}
		backend.Close()
	}
}
