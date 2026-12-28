package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// fakeOAuthUpstream 设备授权假上游（state / token / account 三层 + 计费端点）。
func fakeOAuthUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/plugin/auth/state"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"st-1","authUrl":"https://auth.example/device"}}`))
		case strings.HasPrefix(r.URL.Path, "/v2/plugin/auth/token"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at-1","refreshToken":"rt-1","expiresIn":3600,"domain":"www.workbuddy.cn"}}`))
		case strings.HasPrefix(r.URL.Path, "/v2/plugin/login/account"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"uid":"uid-123","nickname":"tester"}}`))
		case strings.HasSuffix(r.URL.Path, "/get-user-resource"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CycleCapacitySize":1000,"CycleCapacityRemain":777}]}}}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newOAuthPanel(t *testing.T, srv *httptest.Server, authDir string) *Panel {
	t.Helper()
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	return New(Config{Version: "test", Pool: pool.New(""), Upstream: up, AuthDir: authDir})
}

func withOAuthBase(t *testing.T, srv *httptest.Server) {
	t.Helper()
	oldCN, oldGlobal := upstreamBaseCN, upstreamBaseGlobal
	upstreamBaseCN, upstreamBaseGlobal = srv.URL, srv.URL
	t.Cleanup(func() { upstreamBaseCN, upstreamBaseGlobal = oldCN, oldGlobal })
}

func TestLoginStartAndPollSuccess(t *testing.T) {
	srv := fakeOAuthUpstream(t)
	withOAuthBase(t, srv)
	authDir := t.TempDir()
	p := newOAuthPanel(t, srv, authDir)

	// loginStart（cn）
	rec := httptest.NewRecorder()
	p.loginStart(rec, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader(`{"realm":"cn"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("loginStart: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["ok"] != true || m["state"] != "st-1" || m["realm"] != "cn" || m["url"] == "" {
		t.Errorf("loginStart 响应: %v", m)
	}

	// loginPoll 完成：凭证落盘 + 入池 + 余额
	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("loginPoll: %d %s", rec.Code, rec.Body.String())
	}
	m = decodeBody(t, rec)
	if m["done"] != true || m["uid"] != "uid-123" || m["nickname"] != "tester" || m["realm"] != "cn" {
		t.Errorf("loginPoll 响应: %v", m)
	}
	if m["credits"].(float64) != 777 || m["credits_total"].(float64) != 1000 {
		t.Errorf("credits: %v", m)
	}
	if _, err := os.Stat(filepath.Join(authDir, "workbuddy-uid-123.json")); err != nil {
		t.Errorf("凭证文件应落盘: %v", err)
	}
	if _, ok := p.cfg.Pool.Status("uid-123"); !ok {
		t.Error("新账号应已入池")
	}
	// state 已被消费：再次 poll 应 404
	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=st-1", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("已消费 state 应 404，got %d", rec.Code)
	}
}

func TestLoginStartGlobalRealm(t *testing.T) {
	srv := fakeOAuthUpstream(t)
	withOAuthBase(t, srv)
	p := newOAuthPanel(t, srv, t.TempDir())

	rec := httptest.NewRecorder()
	p.loginStart(rec, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", strings.NewReader(`{"realm":"global"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("loginStart global: %d %s", rec.Code, rec.Body.String())
	}
	if m := decodeBody(t, rec); m["realm"] != "global" {
		t.Errorf("realm 应为 global: %v", m)
	}
}

func TestLoginStartUpstreamError(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	withOAuthBase(t, bad)
	p := newOAuthPanel(t, bad, t.TempDir())

	rec := httptest.NewRecorder()
	p.loginStart(rec, httptest.NewRequest(http.MethodPost, "/panel/api/login/start", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("上游失败应 502，got %d %s", rec.Code, rec.Body.String())
	}
}

func seedOAuthSession(p *Panel, state string) {
	p.loginMu.Lock()
	p.logins[state] = loginSession{created: time.Now(), realm: "cn"}
	p.loginMu.Unlock()
}

func TestLoginPollPendingAndErrors(t *testing.T) {
	newCase := func(t *testing.T, handler http.HandlerFunc) (*Panel, *httptest.Server) {
		t.Helper()
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		withOAuthBase(t, srv)
		p := newOAuthPanel(t, srv, t.TempDir())
		seedOAuthSession(p, "s1")
		return p, srv
	}

	// token 接口失败 → done=false + message
	p, _ := newCase(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	rec := httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=s1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("pending: %d", rec.Code)
	}
	if m := decodeBody(t, rec); m["done"] != false || m["message"] == nil {
		t.Errorf("pending 响应: %v", m)
	}

	// token 返回空 accessToken → waiting for login
	p, _ = newCase(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/auth/token") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":""}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	})
	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=s1", nil))
	if m := decodeBody(t, rec); m["done"] != false || m["message"] != "waiting for login" {
		t.Errorf("空 token 响应: %v", m)
	}

	// 账号 uid 含非法字符 → 502 拒绝落盘
	p, _ = newCase(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/auth/token"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at","refreshToken":"rt","expiresIn":3600}}`))
		case strings.Contains(r.URL.Path, "/login/account"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"uid":"bad/uid"}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	})
	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=s1", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "非法字符") {
		t.Errorf("非法 uid 应 502: %d %s", rec.Code, rec.Body.String())
	}

	// 账号信息缺 uid → 502
	p, _ = newCase(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/auth/token"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at","refreshToken":"rt","expiresIn":3600}}`))
		case strings.Contains(r.URL.Path, "/login/account"):
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	})
	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=s1", nil))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "no uid") {
		t.Errorf("缺 uid 应 502: %d %s", rec.Code, rec.Body.String())
	}
}
