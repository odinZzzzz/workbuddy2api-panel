package qqbot

import (
	"strings"
	"testing"
	"time"
)

func TestGatewayDiagnosticRedactsBody(t *testing.T) {
	s := gatewayDiagnostic([]byte(`{"error":{"code":"upstream_timeout","message":"secret chat key sk-secret"},"request_id":"req-123"}`))
	if !strings.Contains(s, "upstream_timeout") || !strings.Contains(s, "req-123") || strings.Contains(s, "secret") {
		t.Fatal(s)
	}
	if safeDiagnosticToken("bad\nlog") != "unknown" {
		t.Fatal("log injection")
	}
}
func TestEmptyRetryPreservesToolCalls(t *testing.T) {
	srv, _ := captureGateway(t, func(round int, _ map[string]any) string {
		if round == 1 {
			return `{"choices":[{"message":{"content":""},"finish_reason":"length"}]}`
		}
		return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
	})
	defer srv.Close()
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchivePath = ""
	cfg.GatewayBase = srv.URL
	b := New(cfg)
	m, e := b.doChatTimeout([]chatMsg{{Role: "user", Content: "test"}}, nil, 2*time.Second)
	if e != nil || len(m.ToolCalls) != 1 {
		t.Fatalf("tools dropped: %#v %v", m, e)
	}
}
func TestEmptyRetryReportsSecondFailure(t *testing.T) {
	srv, _ := captureGateway(t, func(round int, _ map[string]any) string {
		if round == 1 {
			return `{"choices":[{"message":{"content":""}}]}`
		}
		return `{"choices":[]}`
	})
	defer srv.Close()
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchivePath = ""
	cfg.GatewayBase = srv.URL
	_, e := New(cfg).doChatTimeout([]chatMsg{{Role: "user", Content: "test"}}, nil, 2*time.Second)
	if e == nil || !strings.Contains(e.Error(), "empty_retry") {
		t.Fatalf("failure lost: %v", e)
	}
}
