package qqbot

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestFastEmptyAndRetiredFallbackRouting(t *testing.T) {
	for _, tc := range []struct{ body, reason string }{
		{"", "empty_after_cleanup"}, {"<｜｜DSML｜｜ calls></｜｜DSML｜｜ calls>", "empty_after_cleanup"},
		{"本王走神了，再说一遍。", "stale_fallback"}, {"刚想动手查，话没组织好。你再说一遍？", "stale_fallback"}, {fallbackReplyText, "stale_fallback"},
		{"你问的是‘本王走神了，再说一遍’这句提示吗？", ""},
	} {
		t.Run(tc.body, func(t *testing.T) {
			cfg, sent := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": tc.body}}}})
			})
			cfg.ScoreLogFile = filepath.Join(t.TempDir(), "turns")
			cfg.FailAlertUser = 941628696
			b := New(cfg)
			ev := &Event{MessageType: "group", GroupID: 77, UserID: 123, MessageID: -28}
			b.reply(ev, "group:77:u:123", "甲", "在吗", "在吗", nil, "", nil)
			results := sent()
			if len(results) != 1 {
				t.Fatalf("expected 1 send, got %v", results)
			}
			v := results[0]
			if tc.reason != "" {
				if !strings.Contains(v, "send_private_msg") || !strings.Contains(v, `"user_id":941628696`) || !strings.Contains(v, tc.reason) {
					t.Fatal(v)
				}
				if session := b.sessions["group:77:u:123"]; session != nil && len(session.msgs) > 0 {
					t.Fatal("fallback learned")
				}
			} else if !strings.Contains(v, "send_group_msg") || !strings.Contains(v, tc.body) {
				t.Fatal(v)
			}
		})
	}
}
