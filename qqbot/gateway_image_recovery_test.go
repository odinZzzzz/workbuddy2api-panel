package qqbot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestImageInvalidTextRecovery(t *testing.T) {
	for _, image := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "image"}[image], func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p map[string]any
				json.NewDecoder(r.Body).Decode(&p)
				if calls.Add(1) == 1 {
					w.WriteHeader(400)
					w.Write([]byte(`{"error":{"code":"image_invalid"}}`))
					return
				}
				meta, _ := p["metadata"].(map[string]any)
				if meta["conversation_id"] == nil {
					t.Error("missing fresh conversation")
				}
				w.Write([]byte(`{"choices":[{"message":{"content":"在线"}}]}`))
			}))
			defer s.Close()
			c := Default()
			c.MemoryFile = ""
			c.ArchivePath = ""
			c.GatewayBase = s.URL
			c.ReasoningEffort = ""
			m := []chatMsg{{Role: "user", Content: "test"}}
			if image {
				m[0].ImageURLs = []string{"https://example.invalid/a.png"}
			}
			ans, e := New(c).doChatTimeout(m, nil, 3*time.Second)
			if image {
				if e == nil || calls.Load() != 1 {
					t.Fatal("invalid image replayed")
				}
			} else {
				if e != nil || ans.Content != "在线" || calls.Load() != 2 {
					t.Fatalf("%v %v", ans, e)
				}
			}
		})
	}
}
