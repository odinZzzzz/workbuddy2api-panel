package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestVersionEndpoint(t *testing.T) {
	h := NewHandler(Config{
		Pool: testPoolWith(),
		Build: BuildInfo{
			Version:   "1.20.0-panel",
			Commit:    "abc123",
			BuildTime: "2026-12-15T00:00:00Z",
			Features:  []string{"sticky_keep_binding_on_transient"},
		},
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/version", nil))
	if rec.Code != 200 {
		t.Fatalf("code=%d", rec.Code)
	}
	var got BuildInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != "1.20.0-panel" || got.Commit != "abc123" || got.BuildTime != "2026-12-15T00:00:00Z" {
		t.Errorf("unexpected build info: %+v", got)
	}
	if len(got.Features) != 1 || got.Features[0] != "sticky_keep_binding_on_transient" {
		t.Errorf("features=%v", got.Features)
	}
	if got.Platform == "" || got.GoVersion == "" {
		t.Errorf("normalized should fill platform/go_version: %+v", got)
	}
}
