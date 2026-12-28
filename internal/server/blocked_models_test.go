package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panel"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/tokenstore"
)

func TestLoadModelBlocklist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocked_models.json")
	if b, err := LoadModelBlocklist(path); err != nil || len(b.ids) != 0 {
		t.Fatalf("missing optional file: %v %v", b, err)
	}
	for _, c := range []struct {
		raw  string
		want int
	}{
		{`[]`, 0}, {`[" CN:Foo ","cn:foo","global:foo"]`, 2},
		{`null`, -1}, {`{`, -1}, {`["global:"]`, -1}, {`["x"]`, -1},
		{`["auto:x"]`, -1}, {`["cn:*"]`, -1}, {`["cn:x", "cn:global:y"]`, -1},
	} {
		if err := os.WriteFile(path, []byte(c.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := LoadModelBlocklist(path)
		if (err != nil) != (c.want < 0) || err == nil && len(b.ids) != c.want {
			t.Errorf("%s: %v, %v", c.raw, b, err)
		}
	}
}

func TestModelBlocklistCatalogAndTokenIsolation(t *testing.T) {
	dynamicModelsCache.Lock()
	ids, fetched, failed := dynamicModelsCache.ids, dynamicModelsCache.fetched, dynamicModelsCache.lastFail
	dynamicModelsCache.ids, dynamicModelsCache.fetched, dynamicModelsCache.lastFail = nil, time.Time{}, time.Time{}
	dynamicModelsCache.Unlock()
	t.Cleanup(func() {
		dynamicModelsCache.Lock()
		dynamicModelsCache.ids, dynamicModelsCache.fetched, dynamicModelsCache.lastFail = ids, fetched, failed
		dynamicModelsCache.Unlock()
	})
	p := testPoolWith(&auth.Auth{UID: "cn", AccessToken: "cn", ExpiresAt: 9999999999},
		&auth.Auth{UID: "gl", AccessToken: "gl", Domain: "user.workbuddy.ai", ExpiresAt: 9999999999})
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		return 200, `{"code":0,"data":{"models":[{"id":"shared","maxInputTokens":8192,"maxOutputTokens":4096},{"id":"zero","credits":"x0.00","maxInputTokens":8192,"maxOutputTokens":4096}],"agents":[{"name":"cli","models":["shared","zero"]}]}}`, false
	})
	up.GlobalEnabled = true
	store, err := tokenstore.Open("")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := store.Create("limited", 0, time.Time{}, []string{"global:shared", "cn:zero"}, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	const admin = "test-admin"
	var h *Handler
	pn := panel.New(panel.Config{Pool: p, Upstream: up, APIKey: admin, ModelVisible: func(realm, bare string) bool {
		return h.ModelVisible(realm, bare)
	}})
	h = NewHandler(Config{Pool: p, Upstream: up, APIKey: admin, Panel: pn, Tokens: store, GlobalEnabled: true,
		BlockedModels: ModelBlocklist{ids: map[string]bool{"global:shared": true}}})
	check := func(path, key string, status int, want ...string) {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: status=%d want %d", path, w.Code, status)
		}
		if status != 200 {
			return
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		field := "models"
		if path == "/v1/models" {
			field = "data"
			if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Error("per-token model response must not be shared")
			}
		}
		var rows []struct{ ID string }
		if err := json.Unmarshal(result[field], &rows); err != nil || rows == nil {
			t.Fatalf("%s: expected array, got %s", path, result[field])
		}
		var got []string
		for _, row := range rows {
			got = append(got, row.ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", path, got, want)
		}
	}
	check("/v1/models", "wrong", 401)
	check("/panel/api/models", tok.Key, 401)
	check("/v1/models", tok.Key, 200, "cn:zero")
	for _, path := range []string{"/v1/models", "/panel/api/models"} {
		check(path, admin, 200, "cn:shared", "cn:zero", "global:zero")
	}
	h.modelDeny.Deny("cn", "shared")
	h.modelOffline.Deny("global", "zero")
	p.BlockModelBackoff("cn", "zero", "11102 missing model")
	check("/v1/models", admin, 200)
	check("/panel/api/models", admin, 200)
}

func TestModelBlocklistStopsAllChatAdaptersBeforeDispatch(t *testing.T) {
	var calls atomic.Int32
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		calls.Add(1)
		return 200, sseOK, true
	})
	p := testPoolWith(&auth.Auth{UID: "cn", AccessToken: "cn", ExpiresAt: 9999999999},
		&auth.Auth{UID: "gl", AccessToken: "gl", Domain: "user.workbuddy.ai", ExpiresAt: 9999999999})
	block, err := LoadModelBlocklist(filepath.Join("..", "..", "blocked_models.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(Config{Pool: p, Upstream: up, BlockedModels: block, GlobalEnabled: true,
		AnthropicAliases: map[string]string{"claude-test": "global:hy3"}})
	for _, c := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"hy4-preview-f","messages":[]}`},
		{"/v1/chat/completions", `{"model":"auto:hy4-preview-f","messages":[]}`},
		{"/v1/chat/completions", `{"model":"global:HY3","messages":[],"stream":true}`},
		{"/v1/responses", `{"model":"global:quick-answer","input":"hi"}`},
		{"/v1/messages", `{"model":"claude-test","messages":[{"role":"user","content":"hi"}],"max_tokens":10}`},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", c.path, strings.NewReader(c.body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"model_unavailable"`) || w.Header().Get("Retry-After") != "" {
			t.Errorf("%s: %d %s", c.path, w.Code, w.Body.String())
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("blocked model dispatched %d calls", n)
	}
	for _, uid := range []string{"cn", "gl"} {
		if st, _ := p.Status(uid); st.Cooling || st.Disabled || st.ErrTotal != 0 || len(st.RateLimitedModels) != 0 {
			t.Errorf("unexpected account penalty: %s", uid)
		}
	}
}

func TestModelBlocklistAutoSkipsBlockedRealm(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "cn", AccessToken: "cn", ExpiresAt: 9999999999},
		&auth.Auth{UID: "gl", AccessToken: "gl", Domain: "user.workbuddy.ai", ExpiresAt: 9999999999})
	var used, sticky string
	up := newFakeUpstream(t, func(header string) (int, string, bool) {
		used = header
		return 200, sseOK, true
	})
	sess := session.New(session.Config{AvailableForModel: func(model string) []string {
		sticky = model
		return []string{"cn"}
	}})
	h := NewHandler(Config{Pool: p, Upstream: up, GlobalEnabled: true, Session: sess,
		BlockedModels: ModelBlocklist{ids: map[string]bool{"global:shared": true}}})
	post := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto:shared","metadata":{"conversation_id":"test-blocked"},"messages":[{"role":"user","content":"hi"}]}`)))
		return w
	}
	if w := post(); w.Code != 200 || used != "Bearer cn" || sticky != "cn:shared" {
		t.Fatalf("auto fallback: status=%d sticky=%s", w.Code, sticky)
	}
	used = ""
	h.modelOffline.Deny("cn", "shared")
	if w := post(); w.Code != 503 || !strings.Contains(w.Body.String(), "model_offline") || used != "" {
		t.Fatalf("mixed exclusions: %d %s", w.Code, w.Body.String())
	}
}
