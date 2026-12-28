package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 黑名单基本语义：按域拉黑、命中、过期、列表。
func TestModelDenyListBasics(t *testing.T) {
	d := newModelDenyList(time.Hour, "")
	if d.Denied("cn", "gemini-3.5-flash") {
		t.Fatal("初始不该命中")
	}
	d.Deny("cn", "gemini-3.5-flash")
	if !d.Denied("cn", "gemini-3.5-flash") {
		t.Fatal("拉黑后应命中")
	}
	if !d.Denied("cn", "CN:GEMINI-3.5-FLASH") {
		t.Error("大小写应归一化")
	}
	if d.Denied("global", "gemini-3.5-flash") {
		t.Error("CN 的拉黑不应外推到 global 同名模型")
	}
	// 模型名自带的域前缀会被剥掉，实际域以显式 realm 为准；两域记录互不覆盖
	d.Deny("global", "cn:gemini-3.5-flash")
	if !d.Denied("global", "gemini-3.5-flash") || !d.Denied("cn", "gemini-3.5-flash") {
		t.Error("域前缀应被正确解析，且两域互不覆盖")
	}
	if got := d.List(); len(got) != 2 || got[0] != "cn:gemini-3.5-flash" || got[1] != "global:gemini-3.5-flash" {
		t.Errorf("List=%v want [cn:gemini-3.5-flash global:gemini-3.5-flash]", got)
	}
	if d.Denied("cn", "") {
		t.Error("空模型名不该命中")
	}
	d.Deny("cn", "") // 不该 panic / 不该写入空键
	if len(d.List()) != 2 {
		t.Errorf("空键不该入表: %v", d.List())
	}

	// 裸模型名（无域前缀）按历史语义归 cn
	bare := newModelDenyList(time.Hour, "")
	bare.Deny("cn", "hy3")
	if !bare.Denied("", "hy3") || bare.Denied("global", "hy3") {
		t.Error("无域限定的查询应按 cn 语义；global 应隔离")
	}

	// 过期后自动失效
	short := newModelDenyList(30*time.Millisecond, "")
	short.Deny("cn", "x-model")
	if !short.Denied("cn", "x-model") {
		t.Fatal("刚拉黑应命中")
	}
	time.Sleep(45 * time.Millisecond)
	if short.Denied("cn", "x-model") {
		t.Error("过期后不该命中")
	}
	if len(short.List()) != 0 {
		t.Errorf("过期项应从表里清掉: %v", short.List())
	}
}

// 被拉黑的模型不再出现在 /v1/models 里（这就是"过滤不支持的模型"）。
func TestModelListFiltersDeniedModel(t *testing.T) {
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = nil
	dynamicModelsCache.fetched = time.Time{}
	dynamicModelsCache.lastFail = time.Time{}
	dynamicModelsCache.Unlock()

	up := newFakeUpstream(t, func(string) (int, string, bool) {
		return 200, `{"code":0,"data":{"models":[{"id":"good-model"},{"id":"gemini-3.5-flash"}]}}`, false
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	h.modelDeny.Deny("cn", "gemini-3.5-flash")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/models", nil))
	if rec.Code != 200 {
		t.Fatalf("code=%d", rec.Code)
	}
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	found, denied := false, false
	for _, m := range resp.Data {
		if m.ID == "cn:good-model" {
			found = true
		}
		if strings.Contains(m.ID, "gemini-3.5-flash") {
			denied = true
		}
	}
	if !found {
		t.Error("正常模型不应被过滤")
	}
	if denied {
		t.Error("被拉黑的模型仍出现在 /v1/models 里")
	}
}

// 请求被拉黑的模型：直接 400 model_not_allowed，且完全不碰上游（不打号、不换号）。
func TestChatDeniedModelFailsFast(t *testing.T) {
	var calls int32
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		atomic.AddInt32(&calls, 1)
		return 200, `{"code":0,"data":{"choices":[{"message":{"content":"hi"}}]}}`, false
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	h.modelDeny.Deny("cn", "gemini-3.5-flash")

	body := `{"model":"gemini-3.5-flash","messages":[{"role":"user","content":"hi"}],"stream":false}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d want 400, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "model_not_allowed") {
		t.Errorf("body 应含 model_not_allowed: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "no_healthy_account") {
		t.Error("不该再退化成 no_healthy_account")
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Errorf("不该打上游，实际调用 %d 次", n)
	}

	// 未被拉黑的模型仍然正常放行（对照）
	okBody := `{"model":"good-model","messages":[{"role":"user","content":"hi"}],"stream":false}`
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(okBody)))
	if rec2.Code == http.StatusBadRequest && strings.Contains(rec2.Body.String(), "model_not_allowed") {
		t.Error("正常模型不该被拦")
	}
}

// 黑名单必须能跨重启：否则每次发版后 /v1/models 又把不可用模型列出来，
// 客户端再撞一次、号池再被跑空一遍。
func TestModelDenyPersistsAcrossRestart(t *testing.T) {
	path := t.TempDir() + "/model_deny.json"

	// 第一次运行：拉黑然后"进程退出"
	first := newModelDenyList(time.Hour, path)
	first.Deny("global", "gemini-3.5-flash")
	if !first.Denied("global", "gemini-3.5-flash") {
		t.Fatal("同进程内应命中")
	}
	if first.Denied("cn", "gemini-3.5-flash") {
		t.Fatal("不同域不应命中")
	}

	// 第二次运行：新实例从磁盘恢复
	second := newModelDenyList(time.Hour, path)
	if !second.Denied("global", "gemini-3.5-flash") {
		t.Fatal("重启后应仍然命中（否则 /v1/models 会重新列出不可用模型）")
	}
	if second.Denied("cn", "gemini-3.5-flash") {
		t.Error("重启恢复后仍应保持域隔离")
	}
	if got := second.List(); len(got) != 1 || got[0] != "global:gemini-3.5-flash" {
		t.Errorf("List=%v want 1 条 [global:gemini-3.5-flash]", got)
	}

	// 过期项不该被恢复
	third := newModelDenyList(time.Millisecond, path)
	third.Deny("cn", "x-model")
	time.Sleep(20 * time.Millisecond)
	fourth := newModelDenyList(time.Hour, path)
	if fourth.Denied("cn", "x-model") {
		t.Error("已过期条目不该在重启后恢复")
	}

	// 文件损坏时按空表启动，不 panic、不阻塞
	bad := t.TempDir() + "/bad.json"
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if newModelDenyList(time.Hour, bad).Denied("cn", "anything") {
		t.Error("损坏文件应按空表处理")
	}
}

// 11158 的黑名单必须按域隔离：CN 的权限结论不能拒掉 global 同名模型。
func TestModelDenyIsolatedByRealm(t *testing.T) {
	var calls int32
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		atomic.AddInt32(&calls, 1)
		if authz == "Bearer at-gl" {
			return 200, sseOK, true
		}
		return 400, `{"code":11158,"msg":"model [hy3] is not allowed for user type"}`, false
	})
	p := testPoolWith(
		&auth.Auth{UID: "cn1", AccessToken: "at-cn", ExpiresAt: 9999999999},
		&auth.Auth{UID: "gl1", AccessToken: "at-gl", ExpiresAt: 9999999999, Domain: "user.workbuddy.ai"},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	h.modelDeny.Deny("cn", "hy3")
	if !h.modelDeny.Denied("cn", "hy3") || h.modelDeny.Denied("global", "hy3") {
		t.Fatal("前提：应只拉黑 cn:hy3")
	}
	// chat 入口检查：显式 global:hy3 不应被 CN 黑名单拦截，应正常落到 global 账号
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"global:hy3","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("global:hy3 应放行到上游并成功（不能被 CN 黑名单误拦）：code=%d calls=%d body=%s", rec.Code, calls, rec.Body.String())
	}
	// 显式 cn:hy3 必须被入口直接拦掉，不打上游
	calls = 0
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"cn:hy3","messages":[{"role":"user","content":"hi"}]}`)))
	if atomic.LoadInt32(&calls) != 0 || rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), "model_not_allowed") {
		t.Fatalf("cn:hy3 应被 400 快速拦截：code=%d calls=%d body=%s", rec2.Code, calls, rec2.Body.String())
	}
}

// 11166 模型离线：归类为 ErrModelOffline，直接 503 model_offline（不轮转账号、不罚号）。
func TestModelOfflineFailsFast(t *testing.T) {
	var calls int32
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		atomic.AddInt32(&calls, 1)
		return 503, `{"code":11166,"msg":"model [gemini-4-hydrogen] is offline since 10:00"}`, false
	})
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d want 503 body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "model_offline") {
		t.Fatalf("body 应含 model_offline: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "no_healthy_account") {
		t.Error("模型离线不该报 no_healthy_account")
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("模型离线应立即终止轮转（只打 1 次上游），实际 %d 次", n)
	}
	// 账号未被惩罚：都应仍是 healthy
	for _, uid := range []string{"u1", "u2"} {
		st, _ := p.Status(uid)
		if st.Disabled || st.Cooling {
			t.Errorf("模型离线不该罚账号 %s: %+v", uid, st)
		}
	}
	// 第二次同模型请求：入口短路（不再打上游）
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"gemini-4-hydrogen","messages":[{"role":"user","content":"hi"}]}`)))
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("短 TTL 避让内应入口短路，不再打上游；实际 %d 次", n)
	}
	if !strings.Contains(rec2.Body.String(), "model_offline") {
		t.Errorf("第二次也应返回 model_offline: %s", rec2.Body.String())
	}
}

var _ = upstream.ErrModelOffline
