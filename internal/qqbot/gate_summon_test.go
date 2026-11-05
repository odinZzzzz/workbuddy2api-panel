package qqbot

import "testing"

// 激活词语义判断：既要能叫醒，也不能被"顺口提到"误激活。
func TestLooksLikeSummon(t *testing.T) {
	kw := []string{"小八嘎", "龙王", "我去"}
	cases := []struct {
		text   string
		recent []string
		want   bool
		why    string
	}{
		// 明确召唤
		{"小八嘎", nil, true, "只有称呼"},
		{"小八嘎？", nil, true, "只有称呼+问号"},
		{"小八嘎在吗", nil, true, "召唤语气"},
		{"小八嘎出来", nil, true, "召唤语气"},
		{"帮我叫下小八嘎", nil, true, "叫"},
		{"小八嘎帮我查下密码", nil, true, "帮"},
		{"龙王呢", nil, true, "呢"},
		// 明确提及（不该激活）
		{"小八嘎的视频真好看", nil, false, "X的"},
		{"小八嘎真丑", nil, false, "X真"},
		{"我看了小八嘎那个视频", nil, false, "看了X"},
		{"听说小八嘎被封了", nil, false, "听说X"},
		// 纯感叹词
		{"我去", nil, false, "感叹词单独出现"},
		{"我去，这什么鬼", nil, false, "感叹词+短句"},
		// 模糊长句：看上下文
		{"今天打了一晚上排位终于上分了小八嘎你说是吧", nil, false, "无前文 → 不激活"},
		{"今天打了一晚上排位终于上分了小八嘎你说是吧", []string{"小八嘎在吗", "小八嘎？"}, true, "前文在聊 bot → 激活"},
		{"这把打得不错啊兄弟们", []string{"小八嘎在吗"}, false, "消息里没有激活词"},
	}
	for _, c := range cases {
		got := looksLikeSummon(c.recent, c.text, kw)
		if got != c.want {
			t.Errorf("looksLikeSummon(%q, recent=%v) = %v, want %v（%s）",
				c.text, c.recent, got, c.want, c.why)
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
		g.Decide(cfg, "group:1", "闲聊一句", false)
	}
	g.mu.Lock()
	n := len(g.states["group:1"].recent)
	g.mu.Unlock()
	if n != 10 {
		t.Errorf("recent 应保留 10 条，实际 %d", n)
	}
}
