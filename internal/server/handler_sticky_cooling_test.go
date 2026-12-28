// handler_sticky_cooling_test.go 端到端验证「一个会话钉死一个号」：
//
// 粘性号进入冷却（临时状态）时，本次请求借别的号完成，但**绑定必须原样保留**，
// 冷却结束后请求自然回到原号。只有号被禁用/移除才改绑。
package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
)

// TestChatStickyKeepsBindingWhenAccountCooling 冷却中的粘性号不退位：借号完成，
// 绑定不动。这是「不频繁切号」的核心用例。
func TestChatStickyKeepsBindingWhenAccountCooling(t *testing.T) {
	withShortStickyWait(t, 150*time.Millisecond)

	st := newBindStore()
	sess := session.New(session.Config{
		TTL:       time.Minute,
		Store:     st,
		Available: func() []string { return []string{"cool", "good"} },
	})
	p := testPoolWith(
		&auth.Auth{UID: "cool", AccessToken: "at-cool", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	// 粘性号进入软冷却（有到期时刻，属于临时状态）
	p.Cooldown("cool", pool.CoolSoft, time.Hour, "test soft cooldown")

	var used []string
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		used = append(used, authz)
		return 200, sseOK, true
	})
	h := NewHandler(Config{Pool: p, Upstream: up, Session: sess, SoftCooldown: time.Minute})

	sess.Bind("conv-1", "cool")
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[],"metadata":{"conversation_id":"conv-1"}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s（冷却应回落借号，而不是 503）", rec.Code, rec.Body)
	}
	// 绑定必须还是 cool —— 这一单只是借了 good
	if uid, ok := st.lastUID("conv-1"); !ok || uid != "cool" {
		t.Fatalf("冷却时绑定必须保留为 cool，实际 %q ok=%v (binds=%v)", uid, ok, st.binds)
	}
	if len(used) == 0 || strings.Contains(strings.Join(used, ","), "at-cool") {
		t.Fatalf("不该把请求发给冷却中的号，实际 upstream 收到: %v", used)
	}
}

// TestChatStickyRebindsWhenAccountDisabled 禁用是永久状态，必须改绑。
func TestChatStickyRebindsWhenAccountDisabled(t *testing.T) {
	withShortStickyWait(t, 150*time.Millisecond)

	st := newBindStore()
	sess := session.New(session.Config{
		TTL:       time.Minute,
		Store:     st,
		Available: func() []string { return []string{"off", "good"} },
	})
	p := testPoolWith(
		&auth.Auth{UID: "off", AccessToken: "at-off", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	p.Disable("off", "test disabled")

	up := newFakeUpstream(t, func(authz string) (int, string, bool) { return 200, sseOK, true })
	h := NewHandler(Config{Pool: p, Upstream: up, Session: sess, SoftCooldown: time.Minute})

	sess.Bind("conv-2", "off")
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[],"metadata":{"conversation_id":"conv-2"}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	// 禁用号必须解绑，绑定收敛到实际成功的 good
	if uid, ok := st.lastUID("conv-2"); !ok || uid != "good" {
		t.Fatalf("禁用号应改绑到 good，实际 %q ok=%v (binds=%v)", uid, ok, st.binds)
	}
}
