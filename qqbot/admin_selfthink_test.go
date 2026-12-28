package qqbot

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminSelfThinkTrigger(t *testing.T) {
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchivePath = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	b := New(cfg)
	b.loQ = make(chan loopSignal, 16)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/admin/api/selfthink/trigger", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		w := httptest.NewRecorder()
		b.AdminHandler().ServeHTTP(w, req)
		if w.Code != http.StatusAccepted {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
	if len(b.loQ) != 1 {
		t.Fatalf("duplicate trigger: %d", len(b.loQ))
	}
	s := <-b.loQ
	if !s.silent || s.kind != loopSelfThink || !strings.Contains(s.msgs[len(s.msgs)-1].Content, "先发散") {
		t.Fatal("not real selfthink signal")
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/api/selfthink/trigger", nil)
	req.RemoteAddr = "192.0.2.1:12345"
	w := httptest.NewRecorder()
	b.AdminHandler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("auth status=%d", w.Code)
	}
}
