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

// private_chat_test.go —— 私聊必须应，且不白烧「能否插话」judge。
//
// 背景（2026-11-08）：取消唤醒词强制后，私聊也会进 gate。原来的放行条件写的是
// `Reason == "idle"`，但判定后 reason 变成了 no_chime_rules / chime_in，
// 于是私聊在"判定说不插"时被静默丢弃——私聊是直接对话，必须一条条回。

// 私聊里没有激活词也必须回复，且只调一次网关（只有 chat，没有 chime judge）。
func TestPrivateChatAlwaysAnswered(t *testing.T) {
	var mu sync.Mutex
	var gwCalls int
	var sent []string

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gwCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"在。"}}]}`)
	}))
	defer gw.Close()

	ob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, r.URL.Path+" "+string(body))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"status":"ok","retcode":0}`)
	}))
	defer ob.Close()

	cfg := Default()
	cfg.Enabled = true
	cfg.GatewayBase = gw.URL
	cfg.OneBotAPI = ob.URL
	cfg.Model = "cn:test-model"
	cfg.ProfileEnabled = false
	cfg.MemoryFile = ""
	cfg.ArchiveEnabled = false
	cfg.AllowedUsers = []int64{941628696} // 空名单 = 全拒
	cfg.SummonJudgeEnabled = true         // 即使开着，私聊也不该用它
	b := New(cfg)
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()

	// 一条没有任何激活词的普通私聊
	body := `{"post_type":"message","message_type":"private","user_id":941628696,
		"self_id":3467208422,"message_id":1,
		"message":[{"type":"text","data":{"text":"今天天气不错"}}],
		"raw_message":"今天天气不错","sender":{"nickname":"怪我咯"}}`
	resp, err := http.Post(srv.URL+"/onebot", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 等异步 reply 完成
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(sent)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sent) == 0 {
		t.Fatal("私聊消息必须回复，实际一条都没发")
	}
	if !strings.Contains(sent[0], "send_private_msg") {
		t.Errorf("应调 send_private_msg，实际 %s", sent[0])
	}
	// 私聊跳过 chime judge：网关只该被调 1 次（chat 本身）
	if gwCalls != 1 {
		t.Errorf("私聊应只调 1 次模型（chat），实际 %d 次（说明 judge 也被调了）", gwCalls)
	}
}

// 私聊被明确叫停时仍应静默（不能为了"必须回"把叫停也吞掉）。
func TestPrivateChatRespectsSilence(t *testing.T) {
	var mu sync.Mutex
	var sent []string

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"在。"}}]}`)
	}))
	defer gw.Close()
	ob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, r.URL.Path+" "+string(body))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"status":"ok","retcode":0}`)
	}))
	defer ob.Close()

	cfg := Default()
	cfg.Enabled = true
	cfg.GatewayBase = gw.URL
	cfg.OneBotAPI = ob.URL
	cfg.Model = "cn:test-model"
	cfg.ProfileEnabled = false
	cfg.MemoryFile = ""
	cfg.ArchiveEnabled = false
	cfg.AllowedUsers = []int64{941628696} // 空名单 = 全拒
	cfg.InterruptKeywords = []string{"闭嘴"}
	cfg.SilenceSeconds = 60
	b := New(cfg)
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()

	post := func(text string) {
		body, _ := json.Marshal(map[string]any{
			"post_type": "message", "message_type": "private", "user_id": 941628696,
			"self_id": 3467208422, "message_id": 1,
			"message":     []map[string]any{{"type": "text", "data": map[string]string{"text": text}}},
			"raw_message": text, "sender": map[string]string{"nickname": "怪我咯"},
		})
		resp, err := http.Post(srv.URL+"/onebot", "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}

	post("闭嘴") // 触发静默
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	beforeInterrupt := len(sent)
	mu.Unlock()

	post("你好啊") // 静默期内：不该回
	time.Sleep(400 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != beforeInterrupt {
		t.Errorf("静默期内私聊不该回复，静默前 %d 条、现在 %d 条", beforeInterrupt, len(sent))
	}
}
