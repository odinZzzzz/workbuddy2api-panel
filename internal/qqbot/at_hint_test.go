package qqbot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// @ 元信息（"（本条还 @ 了：…）"）只能喂给当轮模型，**不能**进记忆、也不能进历史。
//
// 2026-11-08 线上实证：notes 里真存进了这条系统说明
// （"- （本条还 @ 了：大肥鱼，要提到他们就直呼其名，别念 QQ 号）"），
// 模型把它当成"用户说过的话"，导致人称错乱、答非所问。
func TestAtHintDoesNotPolluteMemoryOrHistory(t *testing.T) {
	var mu sync.Mutex
	var gwCalls int
	var lastUserMsg string

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []chatMsg `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		gwCalls++
		// 记下本轮 user 消息（最后一条 role=user）
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				lastUserMsg = req.Messages[i].Content
				break
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"知道了"}}]}`)
	}))
	defer gw.Close()

	ob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":"ok","retcode":0}`)
	}))
	defer ob.Close()

	cfg := Default()
	cfg.Enabled = true
	cfg.GatewayBase = gw.URL
	cfg.OneBotAPI = ob.URL
	cfg.Model = "cn:test-model"
	cfg.ProfileEnabled = false
	cfg.AllowedGroups = []int64{992511553}
	cfg.RequireAtInGroup = true
	cfg.MemoryFile = "" // 纯内存
	cfg.ArchivePath = t.TempDir() + "/archive.jsonl"
	b := New(cfg)
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()

	const uid = int64(941628696)
	// @ bot + @ 另一个群友 → 触发"（本条还 @ 了：…）"拼接
	body := `{"post_type":"message","message_type":"group","group_id":992511553,
		"user_id":941628696,"self_id":3467208422,"message_id":1,
		"message":[
			{"type":"at","data":{"qq":"3467208422"}},
			{"type":"at","data":{"qq":"1797608251"}},
			{"type":"text","data":{"text":"你们好"}}
		],"raw_message":"你们好","sender":{"nickname":"怪我咯"}}`
	resp, err := http.Post(srv.URL+"/onebot", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 等异步 reply 走完
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := gwCalls > 0
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // 让 appendHistory 落定

	// 1) 本轮 prompt 里**应该**有 @ 元信息（模型需要知道 @ 了谁）
	mu.Lock()
	prompt := lastUserMsg
	mu.Unlock()
	if !strings.Contains(prompt, "本条还 @ 了") {
		t.Errorf("本轮 prompt 应带 @ 元信息，实际：%q", prompt)
	}

	// 2) 记忆里的原话**不能**带
	if b.mem != nil {
		if u, ok := b.mem.Lookup(uid); ok {
			for _, n := range u.Notes {
				if strings.Contains(n, "本条还 @ 了") {
					t.Errorf("记忆被污染：notes 里有 @ 元信息 %q", n)
				}
			}
		}
	}

	// 3) 历史里的 user 消息**不能**带
	key := "group:992511553:u:941628696"
	b.mu.Lock()
	var histUser []string
	if s := b.sessions[key]; s != nil {
		for _, m := range s.msgs {
			if m.Role == "user" {
				histUser = append(histUser, m.Content)
			}
		}
	}
	b.mu.Unlock()
	for _, h := range histUser {
		if strings.Contains(h, "本条还 @ 了") {
			t.Errorf("历史被污染：user 消息里有 @ 元信息 %q", h)
		}
	}
	if len(histUser) == 0 {
		t.Error("历史里应有本轮用户原话")
	}
}
