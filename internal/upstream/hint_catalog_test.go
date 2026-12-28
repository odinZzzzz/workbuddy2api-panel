package upstream

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestGatewayHintKinds(t *testing.T) {
	kinds := []ErrKind{ErrPromptTooLong, ErrImageInvalid, ErrWafBlock, ErrSoftRate, ErrAccountFault,
		ErrSessionDead, ErrSessionRevoked, ErrModelOffline, ErrModelUnsupported, ErrHardCredit, ErrModelBlocked, ErrContentBlocked}
	for _, k := range kinds {
		if GatewayHint(k, "some body", HintContext{}) == "" {
			t.Errorf("kind %v 应有 hint", k)
		}
	}
	for _, k := range []ErrKind{ErrNone, ErrNotFound, ErrServer, ErrBadParams, ErrClient} {
		if h := GatewayHint(k, "some body", HintContext{}); h != "" {
			t.Errorf("kind %v 不应有 hint: %q", k, h)
		}
	}
}

func TestGatewayHint11133And11135(t *testing.T) {
	if h := GatewayHint(ErrClient, `{"code":11133}`, HintContext{}); !strings.Contains(h, "parameters were rejected") {
		t.Errorf("11133 中性 hint: %q", h)
	}
	h := GatewayHint(ErrClient, `{"code":11133}`, HintContext{HasImage: true, ModelInCatalog: true, ModelSupportsImages: false, Model: "text-only-model"})
	if !strings.Contains(h, "text-only-model does not support images") {
		t.Errorf("11133 带图且目录判定不支持: %q", h)
	}
	if h := GatewayHint(ErrClient, `{"code":11133}`, HintContext{HasImage: true, ModelInCatalog: false}); !strings.Contains(h, "parameters were rejected") {
		t.Errorf("目录未收录不应点名图片: %q", h)
	}
	if h := GatewayHint(ErrClient, `{"error":"invalid_image_data"}`, HintContext{}); !strings.Contains(h, "image data rejected") {
		t.Errorf("11135 hint: %q", h)
	}
	if NoHealthyAccountHint() == "" {
		t.Error("NoHealthyAccountHint 不应为空")
	}
}

func TestFrameKindAndHint(t *testing.T) {
	if got := FrameKind(`{"error":{"message":"prompt is too long"}}`); got != ErrPromptTooLong {
		t.Errorf("FrameKind prompt-too-long = %v", got)
	}
	if got := FrameKind(`{"code":6004,"msg":"rate limited"}`); got != ErrSoftRate {
		t.Errorf("FrameKind 6004 = %v", got)
	}
	if got := FrameKind("not-json"); got != ErrNone {
		t.Errorf("非法 JSON 应 ErrNone: %v", got)
	}
	if got := FrameKind(`{"error":{"message":""}}`); got != ErrNone {
		t.Errorf("空 message 应 ErrNone: %v", got)
	}

	called := 0
	fn := FrameHintFunc(func() HintContext { called++; return HintContext{} })
	if fn("") != "" || fn("[DONE]") != "" {
		t.Error("空/[DONE] 应无 hint")
	}
	if called != 0 {
		t.Error("正常帧不应调用 ctxFn")
	}
	if h := fn(`{"error":{"message":"prompt is too long"}}`); h == "" {
		t.Error("error 帧应给出 hint")
	}
	if called != 1 {
		t.Error("error 帧应调用 ctxFn 一次")
	}
}

func TestExtractClientIP(t *testing.T) {
	if got := ExtractClientIP(nil); got != "" {
		t.Errorf("nil 应返回空: %q", got)
	}
	cases := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"无头", nil, ""},
		{"XFF 单值", map[string]string{"X-Forwarded-For": "1.2.3.4"}, "1.2.3.4"},
		{"XFF 多值取首段", map[string]string{"X-Forwarded-For": "1.2.3.4, 5.6.7.8"}, "1.2.3.4"},
		{"XFF 带空格", map[string]string{"X-Forwarded-For": " 1.2.3.4 ,5.6.7.8"}, "1.2.3.4"},
		{"回落 X-Real-IP", map[string]string{"X-Real-IP": "9.9.9.9"}, "9.9.9.9"},
		{"X-Real-IP 去空格", map[string]string{"X-Real-IP": " 9.9.9.9 "}, "9.9.9.9"},
		{"XFF 优先", map[string]string{"X-Forwarded-For": "1.2.3.4", "X-Real-IP": "9.9.9.9"}, "1.2.3.4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			if got := ExtractClientIP(r); got != c.want {
				t.Errorf("ExtractClientIP=%q want %q", got, c.want)
			}
		})
	}
}

func TestDefaultWorkBuddyUA(t *testing.T) {
	c := &Client{}
	if got, want := c.defaultWorkBuddyUA(), "WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.176.0"; got != want {
		t.Errorf("CN 默认 UA = %q, want %q", got, want)
	}
	override := &Client{ClientVersion: "9.9.9", CliVersion: "1.0.0"}
	if got, want := override.defaultWorkBuddyUA(), "WorkBuddy/9.9.9 WorkBuddy/9.9.9 CLI/1.0.0"; got != want {
		t.Errorf("覆盖 UA = %q, want %q", got, want)
	}
	global := &auth.Auth{UID: "g1", Domain: "workbuddy.ai"}
	if got, want := c.defaultWorkBuddyUAFor(global), "workbuddy-ai/5.11.4 workbuddy-ai/5.11.4 CLI/2.176.0"; got != want {
		t.Errorf("global 默认 UA = %q, want %q", got, want)
	}
	if got := (&Client{UserAgent: "custom-ua"}).userAgent(nil); got != "custom-ua" {
		t.Errorf("显式 UserAgent 应优先: %q", got)
	}
}

func resetCatalogForTest(t *testing.T) {
	t.Helper()
	resetModelCatalog()
	resetModelsDev()
	t.Cleanup(func() {
		resetModelCatalog()
		resetModelsDev()
	})
}

func TestValidCapEntry(t *testing.T) {
	if !validCapEntry(ModelCapEntry{ContextLength: 1}) {
		t.Error("context=1 应合法")
	}
	if validCapEntry(ModelCapEntry{ContextLength: 0}) {
		t.Error("context=0 应非法")
	}
	if validCapEntry(ModelCapEntry{ContextLength: 1, MaxOutputTokens: -1}) {
		t.Error("负输出上限应非法")
	}
}

func TestModelCatalogSeedAndRoundTrip(t *testing.T) {
	resetCatalogForTest(t)
	if e, ok := modelCatalogGet("glm-5.2"); !ok || e.ContextLength != 1000000 || e.MaxOutputTokens != 131072 {
		t.Fatalf("种子 glm-5.2 = %+v %v", e, ok)
	}

	path := filepath.Join(t.TempDir(), "model.json")
	resetModelCatalog()
	loadModelCatalogAt(path) // 文件不存在 → 种子
	modelCatalogPutSourced("custom-model-x", 7777, 333, "manual")
	e, ok := modelCatalogGet("custom-model-x")
	if !ok || e.ContextLength != 7777 || e.MaxOutputTokens != 333 || e.Source != "manual" {
		t.Fatalf("put 后 get = %+v %v", e, ok)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("落盘文件缺失: %v", err)
	}
	if !strings.Contains(string(raw), "custom-model-x") {
		t.Errorf("落盘内容缺模型: %s", raw)
	}

	resetModelCatalog()
	loadModelCatalogAt(path)
	if e, ok := modelCatalogGet("custom-model-x"); !ok || e.ContextLength != 7777 {
		t.Fatalf("重载后 get = %+v %v", e, ok)
	}
}

func TestModelCatalogCorruptAndInvalidEntries(t *testing.T) {
	resetCatalogForTest(t)
	dir := t.TempDir()

	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	resetModelCatalog()
	loadModelCatalogAt(corrupt)
	if e, ok := modelCatalogGet("glm-5.2"); !ok || e.ContextLength != 1000000 {
		t.Fatalf("损坏文件应降级种子: %+v %v", e, ok)
	}

	mixed := filepath.Join(dir, "mixed.json")
	if err := os.WriteFile(mixed, []byte(`{"good":{"context_length":123,"source":"manual"},"bad":{"context_length":0,"source":"manual"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resetModelCatalog()
	loadModelCatalogAt(mixed)
	if e, ok := modelCatalogGet("good"); !ok || e.ContextLength != 123 {
		t.Errorf("合法条目应加载: %+v %v", e, ok)
	}
	if _, ok := modelCatalogGet("bad"); ok {
		t.Error("非法条目应被剔除")
	}
}

func TestContextWindowAndMaxOutputListingV4(t *testing.T) {
	resetCatalogForTest(t)

	if got := ContextWindowListingV4("glm-5.2", 5000, nil); got != 5000 {
		t.Errorf("remote 应权威: %d", got)
	}
	if got := ContextWindowListingV4("glm-5.2", 0, nil); got != 1000000 {
		t.Errorf("静态种子表: %d", got)
	}
	if got := ContextWindowListingV4("", 0, nil); got != DefaultContextWindow {
		t.Errorf("空模型应兜底: %d", got)
	}
	modelCatalogPutSourced("custom-model-y", 4242, 111, "manual")
	if got := ContextWindowListingV4("custom-model-y", 0, nil); got != 4242 {
		t.Errorf("第 3 级 model.json: %d", got)
	}
	_, _ = modelsDev.lookup("unknown-model-z") // 记负缓存，避免触发异步拉取
	if got := ContextWindowListingV4("unknown-model-z", 0, nil); got != DefaultContextWindow {
		t.Errorf("全链 miss 应 1M 兜底: %d", got)
	}

	if out, ok := MaxOutputTokensListingV4("glm-5.2", 0, nil); !ok || out != 131072 {
		t.Errorf("静态输出上限: %d %v", out, ok)
	}
	if out, ok := MaxOutputTokensListingV4("glm-5.2", 99, nil); !ok || out != 99 {
		t.Errorf("remote 输出上限: %d %v", out, ok)
	}
	if out, ok := MaxOutputTokensListingV4("custom-model-y", 0, nil); !ok || out != 111 {
		t.Errorf("model.json 输出上限: %d %v", out, ok)
	}
	if out, ok := MaxOutputTokensListingV4("unknown-model-z", 0, nil); ok || out != 0 {
		t.Errorf("未知应省略: %d %v", out, ok)
	}
	if out, ok := MaxOutputTokensListingV4("", 0, nil); ok || out != 0 {
		t.Errorf("空模型应省略: %d %v", out, ok)
	}
	if !modelsDev.negativeFresh("unknown-model-z") {
		t.Error("lookup miss 后应在负缓存有效期内")
	}
	ResetLookupChainForTest()
	if modelsDev.negativeFresh("unknown-model-z") {
		t.Error("ResetLookupChainForTest 后负缓存应清空")
	}
}
