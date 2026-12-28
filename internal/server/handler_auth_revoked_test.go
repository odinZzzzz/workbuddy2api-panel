package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// newHeaderFakeUpstream 允许假上游自定义响应头（模拟 APISIX 401 + WWW-Authenticate）。
func newHeaderFakeUpstream(t *testing.T, behavior func(*http.Request) (int, http.Header, string)) *upstream.Client {
	t.Helper()
	return &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			status, hdr, body := behavior(r)
			if hdr == nil {
				hdr = http.Header{}
			}
			if hdr.Get("Content-Type") == "" {
				hdr.Set("Content-Type", "application/json")
			}
			return &http.Response{StatusCode: status, Header: hdr, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
}

// 明确撤销（401 + WWW-Authenticate "Session has been revoked"）：
//   - 该账号立即禁用（不依赖本地过期时间）；
//   - 原会话绑定解除并收敛到实际成功的账号。
func TestChatSessionRevokedHeaderDisablesAndRebinds(t *testing.T) {
	st := newBindStore()
	sess := session.New(session.Config{
		TTL:       time.Minute,
		Store:     st,
		Available: func() []string { return []string{"bad", "good"} },
	})
	p := testPoolWith(
		&auth.Auth{UID: "bad", AccessToken: "at-bad", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	up := newHeaderFakeUpstream(t, func(r *http.Request) (int, http.Header, string) {
		if r.Header.Get("Authorization") == "Bearer at-bad" {
			h := http.Header{}
			h.Set("Content-Type", "text/html")
			h.Set("WWW-Authenticate", `Bearer realm="copilot", error="invalid_token", error_description="Session has been revoked, please login again"`)
			return 401, h, "<html><head><title>401 Authorization Required</title></head></html>"
		}
		return 200, http.Header{"Content-Type": []string{"text/event-stream"}}, sseOK
	})
	h := NewHandler(Config{Pool: p, Upstream: up, Session: sess, SoftCooldown: time.Minute})

	sess.Bind("conv-rev", "bad")
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[],"metadata":{"conversation_id":"conv-rev"}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s（撤销号应被禁用并轮转到健康号）", rec.Code, rec.Body)
	}
	pst, _ := p.Status("bad")
	if !pst.Disabled {
		t.Fatal("明确撤销的账号必须被禁用（需重新登录）")
	}
	if !strings.Contains(pst.Reason, "revoked") {
		t.Errorf("禁用原因应标明 revoked，实际 %q", pst.Reason)
	}
	if uid, ok := st.lastUID("conv-rev"); !ok || uid != "good" {
		t.Fatalf("撤销号应解绑并收敛到 good，实际 %q ok=%v (binds=%v)", uid, ok, st.binds)
	}
}

// 对照：普通 401（无撤销说明）不按永久撤销处理——不能误杀账号。
func TestChatPlain401DoesNotDisableAccount(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := newHeaderFakeUpstream(t, func(*http.Request) (int, http.Header, string) {
		return 401, http.Header{"Content-Type": []string{"application/json"}}, `{"code":9999,"msg":"bad token"}`
	})
	h := NewHandler(Config{Pool: p, Upstream: up, SoftCooldown: time.Minute})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)))
	pst, _ := p.Status("u1")
	if pst.Disabled {
		t.Fatalf("普通 401 无撤销说明，不应永久禁用账号: %+v", pst)
	}
}
