package qqbot

import "testing"

// 激活词语义判断三态：能定论的给明确值，判不了的交给模型。
func TestSummonVerdictOf(t *testing.T) {
	kw := []string{"小八嘎", "龙王", "我去"}
	cases := []struct {
		text   string
		recent []string
		want   summonVerdict
		why    string
	}{
		// 明确召唤 → yes（规则定论，不花模型）
		{"小八嘎在吗", nil, summonYes, "在吗"},
		{"小八嘎出来", nil, summonYes, "出来"},
		{"帮我叫下小八嘎", nil, summonYes, "叫"},
		{"小八嘎帮我查下密码", nil, summonYes, "帮"},
		{"龙王呢", nil, summonYes, "呢"},
		// 明确提及 → no（在聊它，不是叫它）
		{"小八嘎的视频真好看", nil, summonNo, "X的"},
		{"小八嘎真丑", nil, summonNo, "X真"},
		{"我看了小八嘎那个视频", nil, summonNo, "看了X"},
		{"听说小八嘎被封了", nil, summonNo, "听说X"},
		// 纯感叹词 → no
		{"我去", nil, summonNo, "感叹词单独出现"},
		{"我去，这什么鬼", nil, summonNo, "感叹词+短句"},
		// 判不了 → unsure（交给模型裁决）
		{"小八嘎", nil, summonUnsure, "只有称呼：可能招呼也可能复读"},
		{"小八嘎？", nil, summonUnsure, "只有称呼+问号"},
		{"今天打了一晚上排位终于上分了小八嘎你说是吧", nil, summonUnsure, "模糊长句"},
		{"今天打了一晚上排位终于上分了小八嘎你说是吧", []string{"小八嘎在吗"}, summonUnsure, "模糊长句（前文由模型看）"},
		// 消息里没有激活词 → no
		{"这把打得不错啊兄弟们", []string{"小八嘎在吗"}, summonNo, "没有激活词"},
	}
	for _, c := range cases {
		got := summonVerdictOf(c.recent, c.text, kw)
		if got != c.want {
			t.Errorf("summonVerdictOf(%q, recent=%v) = %v, want %v（%s）",
				c.text, c.recent, got, c.want, c.why)
		}
	}
}

// judge 调用时机：快通道（@ / 明确召唤）不调，其余都调。
//
// 2026-11-08 语义变化：原来是「规则判不了才调」，现在取消唤醒词强制后，
// 普通消息也要进判定 —— 只有 @ 和明确召唤能走规则快通道。
func TestDecideJudgeInvocation(t *testing.T) {
	mk := func() (*Gate, Config) {
		cfg := Default()
		cfg.ActivationKeywords = []string{"小八嘎"}
		cfg.ActivationWindowSeconds = 300
		cfg.CalmKeywords = nil
		cfg.InterruptKeywords = nil
		return NewGate(), cfg
	}

	// 1) 明确召唤：不调 judge
	g, cfg := mk()
	called := 0
	d := g.Decide(cfg, "group:1", "小八嘎在吗", false, func([]string, string) bool {
		called++
		return true
	})
	if called != 0 {
		t.Errorf("明确召唤不该调 judge，实际调用 %d 次", called)
	}
	if !d.Allow || d.Reason != "activated" {
		t.Errorf("应放行且 reason=activated，实际 %+v", d)
	}

	// 2) 明确提及：**也要判定**（在聊它的事，它可以接一句），judge 说能插就放行
	g2, cfg2 := mk()
	called2 := 0
	d2 := g2.Decide(cfg2, "group:2", "小八嘎的视频真好看", false, func([]string, string) bool {
		called2++
		return true
	})
	if called2 != 1 {
		t.Errorf("明确提及也要判定能否插话，应调 1 次 judge，实际 %d 次", called2)
	}
	if !d2.Allow || d2.Reason != "chime_in" {
		t.Errorf("judge 说能插 → 应放行且 reason=chime_in，实际 %+v", d2)
	}

	// 3) 模糊：调 judge，judge 说是 → 放行
	g3, cfg3 := mk()
	called3 := 0
	d3 := g3.Decide(cfg3, "group:3", "小八嘎", false, func(recent []string, text string) bool {
		called3++
		if text != "小八嘎" {
			t.Errorf("judge 收到的文本不对：%q", text)
		}
		return true
	})
	if called3 != 1 {
		t.Errorf("模糊情况应恰好调 1 次 judge，实际 %d", called3)
	}
	if !d3.Allow || d3.Reason != "chime_in" {
		t.Errorf("judge 说是 → 应放行且 reason=chime_in，实际 %+v", d3)
	}

	// 4) 模糊 + judge 说否 → 不放行
	g4, cfg4 := mk()
	d4 := g4.Decide(cfg4, "group:4", "小八嘎", false, func([]string, string) bool { return false })
	if d4.Allow {
		t.Error("judge 说否 → 不该放行")
	}
	if d4.Reason != "no_chime" {
		t.Errorf("reason 应为 no_chime，实际 %q", d4.Reason)
	}

	// 5) judge=nil（降级）：模糊情况按否处理
	g5, cfg5 := mk()
	d5 := g5.Decide(cfg5, "group:5", "小八嘎", false, nil)
	if d5.Allow {
		t.Error("judge=nil 时应按否处理")
	}
	if d5.Reason != "no_chime_rules" {
		t.Errorf("reason 应为 no_chime_rules，实际 %q", d5.Reason)
	}
}

// @ 机器人始终无条件放行（最明确的召唤，不必再问模型）。
func TestDecideAtAlwaysAllows(t *testing.T) {
	g := NewGate()
	cfg := Default()
	cfg.ActivationKeywords = []string{"小八嘎"}
	cfg.ActivationWindowSeconds = 300
	called := 0
	d := g.Decide(cfg, "group:1", "随便说点什么", true, func([]string, string) bool {
		called++
		return false
	})
	if called != 0 {
		t.Errorf("@ 场景不该调 judge，实际 %d 次", called)
	}
	if !d.Allow || d.Reason != "activated_at" {
		t.Errorf("@ 应放行且 reason=activated_at，实际 %+v", d)
	}
}

// 模型回答解析：插/不插都要容错，「不插」不能被当成「插」。
func TestParseChimeVerdict(t *testing.T) {
	cases := map[string]bool{
		"插":         true,
		"插。":        true,
		"可以":        true,
		"该说":        true,
		"不插":        false,
		"不插，人家在聊私事": false,
		"别插":        false,
		"不":         false,
		"否":         false,
		"":          false, // 空按不插
		"我不确定":      false, // 解析不了按不插
		"skip":      false,
	}
	for ans, want := range cases {
		if got := parseChimeVerdict(ans); got != want {
			t.Errorf("parseChimeVerdict(%q) = %v, want %v", ans, got, want)
		}
	}
}

// 上下文窗口保留 10 条。
func TestGateRecentWindow(t *testing.T) {
	g := NewGate()
	cfg := Default()
	cfg.ActivationKeywords = []string{"小八嘎"}
	cfg.ActivationWindowSeconds = 300
	cfg.SilenceSeconds = 60
	cfg.CalmSeconds = 300
	for i := 0; i < 15; i++ {
		g.Decide(cfg, "group:1", "闲聊一句", false, nil)
	}
	g.mu.Lock()
	n := len(g.states["group:1"].recent)
	g.mu.Unlock()
	if n != 10 {
		t.Errorf("recent 应保留 10 条，实际 %d", n)
	}
}
