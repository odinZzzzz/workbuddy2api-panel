package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// fakeModelsUpstream 企业端点返回一个模型；/v3/config 404 → FetchModels 降级到企业端点。
func fakeModelsUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/console/enterprises/personal/models") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"id":"glm-5.2","name":"GLM-5.2","maxInputTokens":1000000,"maxOutputTokens":131072}],"agents":[{"name":"cli","models":["glm-5.2"]}]}}`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestModelsHandler(t *testing.T) {
	srv := fakeModelsUpstream(t)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	p := New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up})

	rec := httptest.NewRecorder()
	p.models(rec, httptest.NewRequest(http.MethodGet, "/panel/api/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("models: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["ok"] != true {
		t.Fatalf("ok 应为 true: %v", m)
	}
	models, _ := m["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models len=%d: %v", len(models), m["models"])
	}
	entry := models[0].(map[string]any)
	if entry["id"] != "cn:glm-5.2" {
		t.Errorf("id 应带 cn: 前缀: %v", entry["id"])
	}
	if entry["context_length"].(float64) != 1000000 || entry["max_output_tokens"].(float64) != 131072 {
		t.Errorf("context_length/max_output_tokens 应透出远端值: %v", entry)
	}
	if entry["supported_efforts"] == nil {
		t.Errorf("supported_efforts 应由静态表兜底: %v", entry)
	}

	// 无可用账号（空池 + global 关闭）→ 503
	pEmpty := New(Config{Version: "test", Pool: newPoolWithAccounts(), Upstream: up})
	rec = httptest.NewRecorder()
	pEmpty.models(rec, httptest.NewRequest(http.MethodGet, "/panel/api/models", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("无账号应 503，got %d %s", rec.Code, rec.Body.String())
	}

	// 上游两路都失败 → 502
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	upBad := &upstream.Client{HTTP: bad.Client(), ChatBaseCN: bad.URL, BillingBaseCN: bad.URL}
	pBad := New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: upBad})
	rec = httptest.NewRecorder()
	pBad.models(rec, httptest.NewRequest(http.MethodGet, "/panel/api/models", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("上游失败应 502，got %d %s", rec.Code, rec.Body.String())
	}
}

func TestPanelModelEntryFields(t *testing.T) {
	mi := upstream.ModelInfo{
		ID: "glm-5.2", Name: "GLM-5.2", DefaultEffort: "high", Efforts: []string{"high", "xhigh"},
		Credits: "3", Description: "desc", Tags: []string{"t"}, Vendor: "zai",
		IsDefault: true, SupportsToolCall: true,
	}
	entry := panelModelEntry("cn", mi, mi.Efforts, mi.DefaultEffort, nil)
	if entry["id"] != "cn:glm-5.2" || entry["name"] != "GLM-5.2" {
		t.Errorf("基本字段: %v", entry)
	}
	if entry["credits"] != "3" || entry["is_default"] != true || entry["supports_tool_call"] != true {
		t.Errorf("能力字段: %v", entry)
	}
	if entry["context_length"] == nil {
		t.Error("应有 context_length")
	}
}

func TestGzipAPIExplicitWriteHeader(t *testing.T) {
	body := strings.Repeat("x", 4096)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(body))
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panel/api/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	withGzipAPI(h).ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Errorf("显式 WriteHeader 状态应保留: %d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("大响应应压缩: %v", rec.Header())
	}
}
