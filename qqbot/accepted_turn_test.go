package qqbot

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAcceptedInterleavedTurns(t *testing.T) {
	first, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	cfg, _ := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		text := "**第二份**"
		if strings.Contains(string(raw), "第一个问题") {
			text = "**第一份**"
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
	})
	cfg.ScoreLogFile = filepath.Join(t.TempDir(), "test.log")
	cfg.RecheckEnabled = false
	ob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "第一份") {
			close(first)
			select {
			case <-release:
			case <-time.After(4 * time.Second):
			}
		}
		fmt.Fprint(w, `{"status":"ok","retcode":0}`)
	}))
	defer ob.Close()
	cfg.OneBotAPI = ob.URL
	b := New(cfg)
	submit := func(id int64, text string) {
		ev := &Event{MessageType: "group", GroupID: 77, UserID: 10, MessageID: id}
		b.reply(ev, "group:77:u:10", "A", text, text, nil, "", nil)
	}
	go func() { defer close(done); submit(-100, "第一个问题") }()
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("first send not reached")
	}
	submit(-101, "第二个问题")
	close(release)
	<-done
	raw, err := os.ReadFile(b.turnFile())
	if err != nil {
		t.Fatal(err)
	}
	pairs := collectReplyPairs(strings.Split(string(raw), "\n"), 10)
	if len(pairs) != 2 || pairs[0].Conversation != "group:77" || pairs[0].MessageID != -101 || pairs[0].In != "第二个问题" || pairs[0].Out != "第二份" || pairs[1].MessageID != -100 || pairs[1].In != "第一个问题" || pairs[1].Out != "第一份" {
		t.Fatalf("wrong turns: %+v", pairs)
	}
	h := b.sessions["group:77:u:10"].msgs
	if len(h) != 4 || h[1].Content != "第二份" || h[3].Content != "第一份" {
		t.Fatalf("wrong confirmed history: %+v", h)
	}
}

func TestDroppedOrUnconfirmedDraftNeverCommitted(t *testing.T) {
	for _, tc := range []struct {
		name, answer, receipt string
		wantCalls             int
	}{{"echo", "八个字以上的同一句话", "", 0}, {"rejected", "这是一条草稿", `{"status":"failed","retcode":1}`, 1}, {"malformed", "这是一条草稿", "garbage", 1}, {"missing_retcode", "这是一条草稿", `{"status":"ok"}`, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, tc.answer)
			})
			cfg.ScoreLogFile = filepath.Join(t.TempDir(), "test.log")
			cfg.FailAlertUser = 0
			calls := 0
			ob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; fmt.Fprint(w, tc.receipt) }))
			defer ob.Close()
			cfg.OneBotAPI = ob.URL
			b := New(cfg)
			ev := &Event{MessageType: "private", UserID: 10, MessageID: 100}
			text := "八个字以上的同一句话"
			b.reply(ev, "private:10", "A", text, text, nil, "", nil)
			if calls != tc.wantCalls {
				t.Fatalf("send count %d", calls)
			}
			if s := b.sessions["private:10"]; s != nil && len(s.msgs) > 0 {
				t.Fatal("draft in history")
			}
			if _, err := os.Stat(b.turnFile()); !os.IsNotExist(err) {
				t.Fatalf("unexpected journal: %v", err)
			}
		})
	}
}
