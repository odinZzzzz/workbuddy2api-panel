package qqbot

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGrowthAgendaBackoffPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agenda.jsonl")
	a := OpenAgenda(p)
	a.Defer("", "研究目标", "失败一", "实验二", []string{"真实结果一"})
	items := a.All()
	if len(items) != 1 {
		t.Fatal(items)
	}
	id := items[0].ID
	if _, ok := a.NextOpen(); ok {
		t.Fatal("future retry must not run")
	}
	a.Defer(id, "研究目标", "失败二", "实验三", []string{"真实结果二"})
	restored := OpenAgenda(p)
	items = restored.All()
	if len(items) != 1 || items[0].ID != id || items[0].Attempts != 2 || items[0].Tried[0] != "真实结果二" {
		t.Fatalf("lost checkpoint: %#v", items)
	}
	due, err := time.Parse(time.RFC3339, items[0].Due)
	if err != nil || time.Until(due) < 29*time.Minute {
		t.Fatalf("no backoff: %v %s", err, items[0].Due)
	}
}

func TestGrowthLowQueueCoalesces(t *testing.T) {
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchivePath = ""
	b := New(cfg)
	b.loQ = make(chan loopSignal, 16)
	for i := 0; i < 12; i++ {
		b.enqueueLow(loopSignal{silent: true, kind: loopSelfThink})
	}
	if len(b.loQ) != 1 {
		t.Fatalf("duplicate background work queued: %d", len(b.loQ))
	}
}

func TestGrowthFallbackKeepsRealCheckpoint(t *testing.T) {
	srv, _ := captureGateway(t, func(round int, _ map[string]any) string {
		if round == 1 {
			return `{"choices":[{"message":{"tool_calls":[{"id":"c1","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
		}
		return `{"choices":[{"message":{"content":""}}]}`
	})
	defer srv.Close()
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchivePath = ""
	cfg.GatewayBase = srv.URL
	cfg.ReasoningEffort = ""
	cfg.ProfileEnabled = false
	b := New(cfg)
	b.runReflective(loopSignal{silent: true, kind: loopSelfThink, ev: &Event{MessageType: "private"}, msgs: []chatMsg{{Role: "user", Content: "研究一件具体的事情"}}})
	items := b.agenda.All()
	if len(items) != 1 || len(items[0].Tried) == 0 {
		t.Fatalf("missing actual tool checkpoint: %#v", items)
	}
	recs := b.trace.Recent(10)
	for _, r := range recs {
		if r.Why == "finished" {
			t.Fatal("fallback falsely finished")
		}
	}
	if !reflectiveIncomplete("试到一半没词了。最后一步是这样的：长长的工具结果") {
		t.Fatal("fallback accepted")
	}
	if !strings.Contains(recs[len(recs)-1].Why, "fallback") {
		t.Fatal(recs)
	}
}
