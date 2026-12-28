package qqbot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// reply_guard_test.go —— 「回复会卡住 / 不回消息」的回归用例。
//
// 四个根因各钉一条：
//   ① 自省长跑占用用户消费者 → 双 worker 后用户回复必须独立完成
//   ② 网关出错兜底串被 stripStageDirections 剥空 → 兜底必须是人话且必发
//   ③ recheck 用全局 120s 超时 → 判定调用必须有界
//   ④ 「你的Claude装好了吗」模型空转 → 确定性直答，不调模型

// waitLoopQueues 等 StartLoop 把两条队列都挂到 Bridge 上（容忍调度抖动）。
func waitLoopQueues(t *testing.T, b *Bridge) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		hi, lo := b.loopQ, b.loQ
		b.mu.Unlock()
		if hi != nil && lo != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("StartLoop 未同时挂上 loopQ / loQ")
}

// 构造「网关 + 假 OneBot」记录器，返回已配置好的 cfg。
func newReplyGuardFixture(t *testing.T, gwHandler http.HandlerFunc) (Config, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var sent []string

	gw := httptest.NewServer(gwHandler)
	t.Cleanup(gw.Close)
	ob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, r.URL.Path+" "+string(body))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"status":"ok","retcode":0}`)
	}))
	t.Cleanup(ob.Close)

	cfg := Default()
	cfg.Enabled = true
	cfg.GatewayBase = gw.URL
	cfg.OneBotAPI = ob.URL
	cfg.Model = "cn:test-model"
	cfg.ProfileEnabled = false
	cfg.MemoryFile = ""
	cfg.ArchiveEnabled = false
	cfg.ArchivePath = ""
	cfg.AllowedUsers = []int64{941628696}
	cfg.RecheckEnabled = true
	return cfg, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}
}

// 等假 OneBot 收到至少 n 条消息（异步 reply / self-status 都走 safeGo）。
func waitSent(t *testing.T, sentFn func() []string, n int, within time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		got := sentFn()
		if len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	return sentFn()
}

// ① 自省 worker 长跑时，用户 worker 独立回复——这是「自省独立线程」的核心契约。
func TestUserReplyIndependentOfSlowSelfThink(t *testing.T) {
	var gwCalls atomic.Int64
	selfGate := make(chan struct{})    // 自省请求进来后卡在这里
	releaseSelf := make(chan struct{}) // 测试结束放行，避免挂住 httptest.Close
	var selfOnce, releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(releaseSelf) }) }
	defer closeRelease()

	cfg, sentFn := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		// 用 messages 里是否含自省 prompt 区分两条链路（不依赖调用顺序）
		bodyStr, _ := json.Marshal(m["messages"])
		isSelf := strings.Contains(string(bodyStr), "没人找你")
		gwCalls.Add(1)
		if isSelf {
			selfOnce.Do(func() { close(selfGate) })
			// 三重兜底：放行信号 / 客户端断连 / 定时器，绝不让 httptest.Close 死等
			select {
			case <-releaseSelf:
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"自省结论"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"用户在。"}}]}`)
	})
	cfg.SelfThinkRounds = 150
	cfg.SelfThinkBudgetSeconds = 900

	b := New(cfg)
	go b.StartLoop()
	waitLoopQueues(t, b)

	// 自省 Signal 投进低优先队列，独立 reflective worker 会卡在网关上
	b.selfThinkOnce()
	select {
	case <-selfGate:
	case <-time.After(3 * time.Second):
		closeRelease()
		t.Fatal("自省请求没到达网关，双 worker 未生效")
	}

	// 此时自省 worker 被占住；用户消息必须仍能立刻回复
	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.enqueueUser(replySignal(ev, "private:941628696", "芥末真辣",
			"你好", "你好", nil, "", nil))
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("enqueueUser 被自省 worker 阻塞（队列/消费者没分离）")
	}

	sent := waitSent(t, sentFn, 1, 3*time.Second)
	if len(sent) == 0 {
		t.Fatal("自省长跑期间用户消息没收到回复")
	}
	if !strings.Contains(sent[0], "send_private_msg") || !strings.Contains(sent[0], "用户在。") {
		t.Errorf("用户 worker 应独立回复真实答案，实际 %s", sent[0])
	}
	if n := gwCalls.Load(); n < 2 {
		t.Errorf("自省(1) + 用户(1) 应各调一次网关，实际 %d", n)
	}
	closeRelease()
}

// ② 网关出错时不再往会话里发兜底话术，改为私聊告警主人，且不触发 recheck。
func TestReplyFailureAlertsAdminNotConversation(t *testing.T) {
	var gwCalls atomic.Int64
	cfg, sentFn := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		gwCalls.Add(1)
		// 模拟线上 context deadline exceeded：有界挂起，别让 httptest.Close 死等
		select {
		case <-r.Context().Done():
		case <-time.After(1500 * time.Millisecond):
		}
	})
	cfg.ChatTimeoutSeconds = 1
	cfg.TimeoutSeconds = 1
	cfg.RecheckEnabled = true
	cfg.FailAlertUser = 941628696
	cfg.FailAlertCooldownSeconds = 60

	b := New(cfg)
	// 会话里的人不是主人：兜底话术不该发给他，告警只发主人。
	ev := &Event{MessageType: "private", UserID: 1001, SelfID: 3467208422}
	b.reply(ev, "private:1001", "路人", "在吗", "在吗", nil, "", nil)

	sent := waitSent(t, sentFn, 1, 3*time.Second)
	if len(sent) != 1 {
		t.Fatalf("失败应只发一条告警，实际 %d 条：%v", len(sent), sent)
	}
	if !strings.Contains(sent[0], "send_private_msg") || !strings.Contains(sent[0], `"user_id":941628696`) {
		t.Errorf("告警应私聊主人 941628696，实际 %s", sent[0])
	}
	if !strings.Contains(sent[0], "生成失败") {
		t.Errorf("告警应说明生成失败，实际 %s", sent[0])
	}
	if strings.Contains(sent[0], fallbackReplyText) {
		t.Errorf("不该再出现兜底话术，实际 %s", sent[0])
	}
	// 不再有兜底重判：网关只被 chat 调一次
	if n := gwCalls.Load(); n != 1 {
		t.Errorf("失败后不该再打 recheck，网关应只调 1 次，实际 %d", n)
	}
}

// ②b 同类失败冷却内只告警一次，避免上游整体故障时把主人刷屏。
func TestFailAlertCooldownSuppressesRepeat(t *testing.T) {
	cfg, sentFn := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"no_healthy_account"}}`)
	})
	cfg.FailAlertUser = 941628696
	cfg.FailAlertCooldownSeconds = 600

	b := New(cfg)
	for i := 0; i < 3; i++ {
		ev := &Event{MessageType: "private", UserID: 1001, SelfID: 3467208422}
		b.reply(ev, "private:1001", "路人", "在吗", "在吗", nil, "", nil)
	}
	sent := waitSent(t, sentFn, 1, 2*time.Second)
	if len(sent) != 1 {
		t.Fatalf("冷却窗口内应只告警 1 条，实际 %d 条", len(sent))
	}
}

// ③ 正文被清洗成空（DSML 残渣）时也不再发兜底，只告警。
func TestReplyEmptyAnswerSilentWithAlert(t *testing.T) {
	cfg, sentFn := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"（把下巴搁在你肩头）"}}]}`)
	})
	cfg.FailAlertUser = 941628696
	b := New(cfg)
	ev := &Event{MessageType: "private", UserID: 1001, SelfID: 3467208422}
	b.reply(ev, "private:1001", "路人", "在吗", "在吗", nil, "", nil)

	sent := waitSent(t, sentFn, 1, 3*time.Second)
	if len(sent) != 1 || !strings.Contains(sent[0], `"user_id":941628696`) {
		t.Fatalf("空正文应只告警主人，实际 %v", sent)
	}
	if strings.Contains(sent[0], fallbackReplyText) {
		t.Fatalf("不该再发兜底话术，实际 %s", sent[0])
	}
}

// ④ recheck 的判定调用必须有界：网关挂住时按「照发」快速返回，不拖 120s。
func TestStillFitsBoundedTimeout(t *testing.T) {
	cfg, _ := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	cfg.RecheckEnabled = true
	cfg.TimeoutSeconds = 120 // 全局超时故意很大，验证走的是 recheckTimeout
	b := New(cfg)

	old := recheckTimeout
	recheckTimeout = 120 * time.Millisecond
	t.Cleanup(func() { recheckTimeout = old })

	start := time.Now()
	if !b.stillFits("在。", []string{"别人插了一句"}) {
		t.Error("判定失败应按「照发」处理")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("recheck 应被 120ms 有界超时打断，实际耗时 %s", elapsed)
	}
}

// ⑤ Claude 状态问题走确定性直答：零模型调用、内容明确、不回「再说一遍」。
func TestClaudeStatusDeterministicReply(t *testing.T) {
	var gwCalls atomic.Int64
	cfg, sentFn := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		gwCalls.Add(1)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"……"}}]}`)
	})
	cfg.SilenceSeconds = 0
	b := New(cfg)
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()

	for _, text := range []string{"你的Claude装好了吗", "claude 装了吗", "Claude CLI 好了没"} {
		body, _ := json.Marshal(map[string]any{
			"post_type": "message", "message_type": "private", "user_id": 941628696,
			"self_id": 3467208422, "message_id": int(time.Now().UnixNano()),
			"message":     []map[string]any{{"type": "text", "data": map[string]string{"text": text}}},
			"raw_message": text, "sender": map[string]string{"nickname": "芥末真辣"},
		})
		resp, err := http.Post(srv.URL+"/onebot", "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}

	sent := waitSent(t, sentFn, 3, 3*time.Second)
	if len(sent) != 3 {
		t.Fatalf("三条 Claude 状态问题都应直答，实际发了 %d 条", len(sent))
	}
	for i, s := range sent {
		if !strings.Contains(s, "没装 Claude") || !strings.Contains(s, "deepseek_code") {
			t.Errorf("第 %d 条直答内容不对: %s", i+1, s)
		}
		if strings.Contains(s, "再说一遍") || strings.Contains(s, "……") {
			t.Errorf("第 %d 条不该再是空转兜底: %s", i+1, s)
		}
	}
	if n := gwCalls.Load(); n != 0 {
		t.Errorf("确定性直答不该调模型，实际调了 %d 次", n)
	}
}

// ⑥ selfStatusReply 不误伤普通闲聊。
func TestSelfStatusReplyNonMatch(t *testing.T) {
	for _, s := range []string{"在吗", "今天天气不错", "帮我查一下密码", "装个插件试试"} {
		if ans, ok := selfStatusReply(s); ok {
			t.Errorf("普通消息 %q 不该命中直答，got %q", s, ans)
		}
	}
}
