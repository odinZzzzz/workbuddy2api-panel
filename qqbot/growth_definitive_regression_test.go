package qqbot

import (
	"os"
	"path/filepath"
	"testing"
)

// A successful inventory lookup is a research input, not a reason to remove
// all tools from background reflection. Ordinary user queries retain the shortcut.
func TestGrowthInventoryKeepsResearchTools(t *testing.T) {
	for _, silent := range []bool{true, false} {
		label := "user"
		if silent {
			label = "reflective"
		}
		t.Run(label, func(t *testing.T) {
			srv, bodies := captureGateway(t, func(round int, body map[string]any) string {
				if round == 1 {
					return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"inventory","type":"function","function":{"name":"gunsmith_card_list","arguments":"{}"}}]}}]}`
				}
				if round == 2 && silent {
					return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"research","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
				}
				return `{"choices":[{"message":{"content":"资料盘点已完成，已检查下一步研究所需信息。"}}]}`
			})
			defer srv.Close()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "inventory.md"), []byte("keys: 枪型\n目前收录的枪型：M700\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := Default()
			cfg.GatewayBase = srv.URL
			cfg.MemoryFile = ""
			cfg.ArchivePath = ""
			cfg.ProfileEnabled = false
			cfg.KBDir = dir
			cfg.KBEnabled = true
			b := New(cfg)
			_, err := b.exploreLoopWith(&Event{MessageType: "private"}, []chatMsg{{Role: "user", Content: "盘点资料，再继续研究缺口"}}, exploreLimits{soft: 5, hard: 8, budgetSec: 10, silent: silent})
			if err != nil {
				t.Fatal(err)
			}
			requests := bodies()
			if len(requests) < 2 {
				t.Fatalf("expected tool result feedback, requests=%d", len(requests))
			}
			_, hasTools := requests[1]["tools"]
			if hasTools != silent {
				t.Fatalf("silent=%v: second request tools=%v", silent, hasTools)
			}
			if silent && len(requests) < 3 {
				t.Fatalf("reflection stopped before research call; requests=%d", len(requests))
			}
		})
	}
}
