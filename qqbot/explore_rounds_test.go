package qqbot

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// explore_rounds_test.go —— 「20 轮不硬掐、判断有意义就续、最高 100 轮」。
//
// 这套逻辑的风险是两头：
//   ① 判得太松 → 模型为了继续而继续，把软上限变成摆设，白烧 100 轮
//   ② 判得太紧 → 明明还有下一步却被掐死，用户拿不到结果
// 所以测试重点是**判定解析**和**到点真的会问**。

// 「没有」含「有」、「不想继续」含「继续」——先否后是的顺序不能反。
func TestParseKeepGoing(t *testing.T) {
	stop := []string{
		"停", "没有", "不是", "不继续", "不想继续", "没思路", "否",
		"stop", "no", "算了", "",
	}
	for _, a := range stop {
		if parseKeepGoing(a) {
			t.Errorf("应判停: %q", a)
		}
	}
	goOn := []string{
		"继续", "有", "是的", "可以", "继续试", "yes", "go", "continue",
		"有明确下一步：查 ttwid 接口",
	}
	for _, a := range goOn {
		if !parseKeepGoing(a) {
			t.Errorf("应判续: %q", a)
		}
	}
}

// 软上限到点必须真的去问模型，而不是直接收尾。
// 用 1 秒预算 + 小软上限逼近检查点。
func TestExploreSoftLimitAsksBeforeStopping(t *testing.T) {
	var judged bool
	srv, _ := captureGateway(t, func(round int, body map[string]any) string {
		// 第 1 次是探索首轮（要调工具），第 2 次是续期判定
		if round == 1 {
			return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
		}
		// 判定：明确说停
		if round == 2 {
			judged = true
			return `{"choices":[{"message":{"content":"停"}}]}`
		}
		return `{"choices":[{"message":{"content":"收尾结论。"}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	cfg.ArchivePath = ""
	cfg.ExploreBudgetSeconds = 1 // 1 秒就到检查点
	cfg.ExploreSoftRounds = 2
	cfg.MaxToolRounds = 100
	b := New(cfg)

	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	start := time.Now()
	_, err := b.chat("private:941628696", ev, "帮我查一下记录", "帮我查一下记录", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Errorf("跑太久，判定路径可能没生效")
	}
	if !judged {
		t.Error("软上限到点应该问一次模型「还要不要继续」，实际没问")
	}
}

// 判定函数本身：说「继续」→ true，说「停」→ false，调用失败按停。
func TestShouldKeepExploring(t *testing.T) {
	msgs := []chatMsg{
		{Role: "system", Content: "sys"},
		{Role: "tool", Content: "curl: (7) Failed to connect to ttwid.bytedance.com"},
		{Role: "assistant", Content: "换条路试试"},
		{Role: "tool", Content: "HTTP 403 from tikwm.com"},
	}

	for _, tc := range []struct {
		reply string
		want  bool
	}{
		{`{"choices":[{"message":{"content":"继续"}}]}`, true},
		{`{"choices":[{"message":{"content":"停"}}]}`, false},
		{`{"choices":[{"message":{"content":"没有明确下一步了"}}]}`, false},
	} {
		srv, bodies := captureGateway(t, func(_ int, _ map[string]any) string { return tc.reply })
		cfg := Default()
		cfg.GatewayBase = srv.URL
		cfg.MemoryFile = ""
		b := New(cfg)
		got := b.shouldKeepExploring(msgs, 20)
		srv.Close()
		if got != tc.want {
			t.Errorf("reply=%s 判定应为 %v，got %v", tc.reply, tc.want, got)
		}
		// prompt 必须带上最近几步的实际结果，否则模型没依据判
		bs := bodies()
		if len(bs) != 1 {
			t.Fatalf("判定应只调 1 次模型，got %d", len(bs))
		}
		raw, _ := json.Marshal(bs[0])
		if !strings.Contains(string(raw), "Failed to connect") {
			t.Error("判定 prompt 里应包含最近的工具结果")
		}
	}
}

// 判定调用失败时必须按「停」处理——宁可早收，也不能因为网络抖动一直挂。
func TestShouldKeepExploringFailsClosed(t *testing.T) {
	cfg := Default()
	cfg.GatewayBase = "http://127.0.0.1:1" // 必然连不上
	cfg.MemoryFile = ""
	b := New(cfg)
	if b.shouldKeepExploring([]chatMsg{{Role: "tool", Content: "x"}}, 20) {
		t.Error("判定失败应按停处理")
	}
}

// 硬顶必须兜住：续期用得再多也不超过 MaxToolRounds。
func TestExploreHardCapRespected(t *testing.T) {
	srv, bodies := captureGateway(t, func(_ int, _ map[string]any) string {
		return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	cfg.ArchivePath = ""
	cfg.ExploreBudgetSeconds = 2
	cfg.ExploreSoftRounds = 2
	cfg.ExploreExtendSeconds = 1
	cfg.ExploreMaxExtendSeconds = 8
	cfg.ExploreMaxExtends = 2
	cfg.MaxToolRounds = 8 // 硬顶取小值便于观察
	b := New(cfg)

	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	_, err := b.chat("private:941628696", ev, "帮我查一下记录", "帮我查一下记录", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	// 请求数 = 探索轮 + 判定轮 + 收尾轮，给足余量但不能是无限
	if n := len(bodies()); n > 40 {
		t.Errorf("硬顶没兜住，请求数 %d", n)
	}
}

// 默认值必须符合「20 软 / 100 硬」的约定。
func TestExploreDefaults(t *testing.T) {
	cfg := Default()
	if cfg.ExploreSoftRounds != 20 {
		t.Errorf("软上限默认应为 20，got %d", cfg.ExploreSoftRounds)
	}
	if cfg.MaxToolRounds != 100 {
		t.Errorf("硬顶默认应为 100，got %d", cfg.MaxToolRounds)
	}
	if cfg.ExploreMaxExtends != 4 {
		t.Errorf("续期次数默认应为 4（20+4×20=100），got %d", cfg.ExploreMaxExtends)
	}
	if !strings.Contains("", "") { // 占位，保持 strings 引用
		t.Fatal("unreachable")
	}
}

// 自省三条边界：用户优先、静默、有硬顶。
func TestSelfThink(t *testing.T) {
	// ① busy 时直接跳过，一次模型都不调
	srv, bodies := captureGateway(t, func(_ int, _ map[string]any) string {
		return `{"choices":[{"message":{"content":"不该被调到"}}]}`
	})
	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	cfg.ArchivePath = ""
	b := New(cfg)
	b.busy.Store(true)
	b.selfThinkOnce()
	if n := len(bodies()); n != 0 {
		t.Errorf("busy 时应跳过自省，实际调了 %d 次模型", n)
	}
	b.busy.Store(false)
	srv.Close()

	// ② 空闲时会真的跑一轮，且用的是自省 prompt
	srv2, bodies2 := captureGateway(t, func(round int, _ map[string]any) string {
		if round == 1 {
			return `{"choices":[{"message":{"content":"我研究了一下抖音下载。","tool_calls":[]}}]}`
		}
		return `{"choices":[{"message":{"content":"结论：走 tikwm。"}}]}`
	})
	defer srv2.Close()
	cfg2 := Default()
	cfg2.GatewayBase = srv2.URL
	cfg2.MemoryFile = ""
	cfg2.ProfileEnabled = false
	cfg2.KBEnabled = false
	cfg2.ArchivePath = ""
	cfg2.SelfThinkRounds = 10
	cfg2.SelfThinkBudgetSeconds = 5
	b2 := New(cfg2)
	b2.selfThinkOnce()
	bs := bodies2()
	if len(bs) == 0 {
		t.Fatal("空闲时自省应该真的跑")
	}
	raw, _ := json.Marshal(bs[0])
	if !strings.Contains(string(raw), "没人找你") {
		t.Error("自省应使用自省专用的 prompt")
	}
	// 自省结束要把 busy 放回去，否则之后所有消息都被跳过
	if b2.busy.Load() {
		t.Error("自省结束后 busy 必须复位")
	}
}

// 默认值：每小时一次、150 轮上限、默认开启。
func TestSelfThinkDefaults(t *testing.T) {
	cfg := Default()
	if !cfg.SelfThinkEnabled {
		t.Error("自省默认应开启")
	}
	if cfg.SelfThinkIntervalMinutes != 60 {
		t.Errorf("间隔默认应为 60 分钟，got %d", cfg.SelfThinkIntervalMinutes)
	}
	if cfg.SelfThinkRounds != 150 {
		t.Errorf("轮数硬顶默认应为 150，got %d", cfg.SelfThinkRounds)
	}
	if cfg.SelfThinkRounds < 100 || cfg.SelfThinkRounds > 150 {
		t.Errorf("用户要求 100~150 轮，got %d", cfg.SelfThinkRounds)
	}
}
