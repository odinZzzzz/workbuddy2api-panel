package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/tokenstore"
)

// newTokenPanel 构造一个带真实 tokenstore 的面板（临时目录，测试结束关闭）。
func newTokenPanel(t *testing.T) *Panel {
	t.Helper()
	dir := t.TempDir()
	store, err := tokenstore.Open(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatalf("open tokenstore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(Config{Version: "test", APIKey: "k", Tokens: store})
}

// doReq 直接调用 handler（不经路由），pathID 非空时注入 PathValue。
func doReq(h func(http.ResponseWriter, *http.Request), method, body, pathID string) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, "/x", nil)
	} else {
		r = httptest.NewRequest(method, "/x", strings.NewReader(body))
	}
	if pathID != "" {
		r.SetPathValue("id", pathID)
	}
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是合法 JSON: %v\n%s", err, rec.Body.String())
	}
	return m
}

// toTokenView：字段映射 + 过期/配额超限判定 + 到期时间只在非零值时输出。
func TestToTokenView(t *testing.T) {
	p := newTokenPanel(t)
	now := time.Now()

	tok := tokenstore.Token{
		ID: "id1", Name: "n", Key: "sk-abcdef123456", Enabled: true,
		CreatedAt:    now.Add(-time.Hour),
		QuotaCredits: 10, UsedCredits: 11, // 已超额
		UsedRequests: 3, AllowedModels: []string{"cn:a"}, Note: "note",
		ExpiresAt: now.Add(-time.Minute), // 已过期
	}
	v := p.toTokenView(tok, now)
	if v.ID != "id1" || v.Name != "n" {
		t.Errorf("基础字段映射错误: %+v", v)
	}
	if v.Key == tok.Key {
		t.Error("Key 必须打码，不能回显原文")
	}
	if !v.Expired {
		t.Error("ExpiresAt 已过，Expired 应为 true")
	}
	if !v.QuotaExceeded {
		t.Error("UsedCredits > QuotaCredits，QuotaExceeded 应为 true")
	}
	if v.ExpiresAt == "" {
		t.Error("非零 ExpiresAt 应输出 RFC3339")
	}

	// 零值 ExpiresAt = 永不过期 → 不输出 expires_at
	v2 := p.toTokenView(tokenstore.Token{ID: "id2", ExpiresAt: time.Time{}}, now)
	if v2.ExpiresAt != "" {
		t.Errorf("零值 ExpiresAt 不应输出，得到 %q", v2.ExpiresAt)
	}
	if v2.Expired {
		t.Error("永不过期不应判定为 expired")
	}
}

// tokensList：未启用令牌管理时返回 disabled 标记，而不是 501。
func TestTokensListDisabled(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k"}) // Tokens = nil
	rec := doReq(p.tokensList, "GET", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	m := decodeBody(t, rec)
	if m["disabled"] != true {
		t.Errorf("disabled 应为 true，得到 %v", m["disabled"])
	}
}

func TestTokensListWithTokens(t *testing.T) {
	p := newTokenPanel(t)
	if _, err := p.cfg.Tokens.Create("a", 0, time.Time{}, nil, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	rec := doReq(p.tokensList, "GET", "", "")
	m := decodeBody(t, rec)
	list, ok := m["tokens"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("应返回 1 个令牌，得到 %v", m["tokens"])
	}
}

// tokensCreate：正常创建返回完整 key（仅此一次），并支持纯日期过期。
func TestTokensCreateOK(t *testing.T) {
	p := newTokenPanel(t)
	body := `{"name":"t1","quota_credits":5,"expires_at":"2027-01-02","allowed_models":["cn:a"],"note":"n","rpm":10,"max_concurrency":2}`
	rec := doReq(p.tokensCreate, "POST", body, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	tok, _ := m["token"].(map[string]any)
	key, _ := tok["key"].(string)
	if !strings.HasPrefix(key, "sk-") {
		t.Errorf("创建响应应回显完整 key，得到 %q", key)
	}
	// 纯日期应被解析为当天 23:59:59
	if exp, _ := tok["expires_at"].(string); !strings.Contains(exp, "2027-01-02") {
		t.Errorf("expires_at 应落在 2027-01-02，得到 %q", exp)
	}
}

func TestTokensCreateErrors(t *testing.T) {
	p := newTokenPanel(t)
	cases := []struct {
		name string
		body string
		want int
	}{
		{"非法 JSON", `{`, http.StatusBadRequest},
		{"非法日期", `{"name":"a","expires_at":"not-a-date"}`, http.StatusBadRequest},
		{"负配额", `{"name":"a","quota_credits":-1}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := doReq(p.tokensCreate, "POST", c.body, "")
		if rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d; body=%s", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}

// tokensCreate：未启用时 501。
func TestTokensCreateDisabled(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k"})
	rec := doReq(p.tokensCreate, "POST", `{"name":"a"}`, "")
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501", rec.Code)
	}
}

// tokensToggle：无 body 时取反；显式 enabled 时按显式值。
func TestTokensToggle(t *testing.T) {
	p := newTokenPanel(t)
	tok, err := p.cfg.Tokens.Create("a", 0, time.Time{}, nil, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 默认创建是启用 → 无 body 取反应变成禁用
	rec := doReq(p.tokensToggle, "POST", "", tok.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	got, _ := m["token"].(map[string]any)
	if got["enabled"] != false {
		t.Errorf("无 body 应取反为 false，得到 %v", got["enabled"])
	}

	// 显式 enabled=true
	rec = doReq(p.tokensToggle, "POST", `{"enabled":true}`, tok.ID)
	m = decodeBody(t, rec)
	got, _ = m["token"].(map[string]any)
	if got["enabled"] != true {
		t.Errorf("显式 enabled=true 应生效，得到 %v", got["enabled"])
	}
}

func TestTokensToggleNotFound(t *testing.T) {
	p := newTokenPanel(t)
	rec := doReq(p.tokensToggle, "POST", "", "nope")
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestTokensReset(t *testing.T) {
	p := newTokenPanel(t)
	tok, _ := p.cfg.Tokens.Create("a", 0, time.Time{}, nil, "", 0, 0)
	rec := doReq(p.tokensReset, "POST", "", tok.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(p.tokensReset, "POST", "", "nope")
	if rec.Code != http.StatusNotFound {
		t.Errorf("不存在应 404，得到 %d", rec.Code)
	}
}

func TestTokensDelete(t *testing.T) {
	p := newTokenPanel(t)
	tok, _ := p.cfg.Tokens.Create("a", 0, time.Time{}, nil, "", 0, 0)
	rec := doReq(p.tokensDelete, "DELETE", "", tok.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	if n := len(p.cfg.Tokens.List()); n != 0 {
		t.Errorf("删除后应剩 0 个，实际 %d", n)
	}
	rec = doReq(p.tokensDelete, "DELETE", "", tok.ID)
	if rec.Code != http.StatusNotFound {
		t.Errorf("重复删除应 404，得到 %d", rec.Code)
	}
}

// findToken：nil store / 找不到 / 找到（且返回副本，不泄漏内部指针）。
func TestFindToken(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k"})
	if got := p.findToken("x"); got != nil {
		t.Error("Tokens 为 nil 时应返回 nil")
	}

	p = newTokenPanel(t)
	if got := p.findToken("nope"); got != nil {
		t.Error("不存在时应返回 nil")
	}
	tok, _ := p.cfg.Tokens.Create("a", 0, time.Time{}, nil, "", 0, 0)
	got := p.findToken(tok.ID)
	if got == nil || got.ID != tok.ID {
		t.Fatalf("应找到令牌 %s，得到 %+v", tok.ID, got)
	}
	got.Name = "被改了"
	if again := p.findToken(tok.ID); again.Name == "被改了" {
		t.Error("findToken 应返回副本，不能把内部状态改坏")
	}
}

func TestTokensLimits(t *testing.T) {
	p := newTokenPanel(t)
	tok, _ := p.cfg.Tokens.Create("a", 0, time.Time{}, nil, "", 0, 0)

	rec := doReq(p.tokensLimits, "POST", `{"rpm":5,"max_concurrency":2}`, tok.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	got, _ := m["token"].(map[string]any)
	if got["rpm"] != float64(5) {
		t.Errorf("rpm = %v, want 5", got["rpm"])
	}

	if rec := doReq(p.tokensLimits, "POST", `{`, tok.ID); rec.Code != http.StatusBadRequest {
		t.Errorf("非法 JSON 应 400，得到 %d", rec.Code)
	}
	if rec := doReq(p.tokensLimits, "POST", `{"rpm":1}`, "nope"); rec.Code != http.StatusNotFound {
		t.Errorf("不存在应 404，得到 %d", rec.Code)
	}
}

// getConfig：未注入 LoadConfig 时 501；注入后回显 path + config。
func TestGetConfig(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k"})
	if rec := doReq(p.getConfig, "GET", "", ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("未注入时应 501，得到 %d", rec.Code)
	}

	p = New(Config{
		Version: "test", APIKey: "k",
		ConfigPath: "/tmp/config.json",
		LoadConfig: func() (any, error) { return map[string]any{"model": "x"}, nil },
	})
	rec := doReq(p.getConfig, "GET", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["path"] != "/tmp/config.json" {
		t.Errorf("path = %v", m["path"])
	}
	if m["config"] == nil {
		t.Error("应回显 config")
	}
}

func TestGetConfigLoadError(t *testing.T) {
	p := New(Config{
		Version: "test", APIKey: "k",
		LoadConfig: func() (any, error) { return nil, errTest },
	})
	if rec := doReq(p.getConfig, "GET", "", ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("LoadConfig 出错应 500，得到 %d", rec.Code)
	}
}

// saveConfig：未注入 501；正常返回 restart_required（nil 归一为 []）；
// 校验失败 400 且不写盘。
func TestSaveConfig(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k"})
	if rec := doReq(p.saveConfig, "POST", `{}`, ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("未注入时应 501，得到 %d", rec.Code)
	}

	var gotRaw string
	p = New(Config{
		Version: "test", APIKey: "k",
		SaveConfig: func(raw []byte) ([]string, error) {
			gotRaw = string(raw)
			return nil, nil // 无重启项 → 应归一为 []
		},
	})
	rec := doReq(p.saveConfig, "POST", `{"a":1}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	if gotRaw != `{"a":1}` {
		t.Errorf("原始 body 应透传，得到 %q", gotRaw)
	}
	m := decodeBody(t, rec)
	if rr, ok := m["restart_required"].([]any); !ok || len(rr) != 0 {
		t.Errorf("restart_required 应为空数组，得到 %v", m["restart_required"])
	}

	// 校验失败 → 400
	p = New(Config{
		Version: "test", APIKey: "k",
		SaveConfig: func([]byte) ([]string, error) { return nil, errTest },
	})
	if rec := doReq(p.saveConfig, "POST", `{}`, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("校验失败应 400，得到 %d", rec.Code)
	}
}

// errTest 测试用固定错误。
var errTest = &testError{}

type testError struct{}

func (*testError) Error() string { return "boom" }
