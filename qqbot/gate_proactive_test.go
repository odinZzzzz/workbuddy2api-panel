package qqbot

import (
	"testing"
	"time"
)

// gate_proactive_test.go —— 「所有消息都进判定」+ 主动插话节流。
//
// 需求背景（2026-11-08）：用户要求「不再强制唤醒词」「所有消息都读取」——
// bot 自己判断该不该插话，而不是"叫一声应一声"。
// 代价是每条消息一次轻量调用，所以主动插话必须节流，否则群里会被刷屏。

// newChimeCfg 造一个可控的闸门配置：没有中断/冷静词干扰，节流参数显式。
func newChimeCfg() Config {
	c := Default()
	c.ActivationKeywords = []string{"小八嘎"}
	c.InterruptKeywords = nil
	c.CalmKeywords = nil
	c.ActivationWindowSeconds = 300
	c.SilenceSeconds = 0
	c.ProactiveCooldownSeconds = 300
	c.ProactivePerHour = 6
	c.NoProactive = false
	return c
}

// 没有命中任何唤醒词的消息，也必须进入「能否插话」判定（核心行为变化）。
func TestDecideRoutesPlainMessageToJudge(t *testing.T) {
	g := NewGate()
	c := newChimeCfg()

	called := 0
	d := g.Decide(c, "group:1", "这把我打了 20 杀", false, func(recent []string, text string) bool {
		called++
		// judge 必须收到当前消息和房间上下文
		if text != "这把我打了 20 杀" {
			t.Errorf("judge 收到的文本不对：%q", text)
		}
		if len(recent) == 0 || recent[len(recent)-1] != "这把我打了 20 杀" {
			t.Errorf("judge 应收到含当前消息的房间上下文，实际 %v", recent)
		}
		return true
	})

	if called != 1 {
		t.Fatalf("普通消息也应调一次 judge，实际 %d 次", called)
	}
	if !d.Allow || d.Reason != "chime_in" {
		t.Errorf("judge 说能插 → 应放行且 reason=chime_in，实际 %+v", d)
	}
}

// @ 和明确召唤走规则快通道，不花模型。
func TestDecideFastPathsSkipJudge(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		atBot bool
		want  string // 期望 reason
	}{
		{"@ 机器人", "随便说点什么", true, "activated_at"},
		{"明确召唤-在吗", "小八嘎在吗", false, "activated"},
		{"明确召唤-帮", "小八嘎帮我查下密码", false, "activated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGate()
			c := newChimeCfg()
			called := 0
			d := g.Decide(c, "group:1", tc.text, tc.atBot, func([]string, string) bool {
				called++
				return true
			})
			if called != 0 {
				t.Errorf("快通道不该调 judge，实际 %d 次", called)
			}
			if !d.Allow || d.Reason != tc.want {
				t.Errorf("期望 Allow=true reason=%q，实际 %+v", tc.want, d)
			}
		})
	}
}

// 主动插话有冷却：判定通过插了一句之后，冷却期内不再判定。
func TestDecideProactiveCooldown(t *testing.T) {
	g := NewGate()
	c := newChimeCfg()
	c.ProactiveCooldownSeconds = 300

	called := 0
	judge := func([]string, string) bool { called++; return true }

	// 第一次：判定通过 → 插话，计入节流
	if d := g.Decide(c, "group:1", "这枪配得不错", false, judge); !d.Allow {
		t.Fatalf("首次应允许插话：%+v", d)
	}
	if called != 1 {
		t.Fatalf("首次应调 1 次 judge，实际 %d", called)
	}

	// 第二次（冷却期内）：不该再判定
	d := g.Decide(c, "group:1", "换个话题聊聊", false, judge)
	if called != 1 {
		t.Errorf("冷却期内不该调 judge，实际累计 %d 次", called)
	}
	if d.Allow {
		t.Errorf("冷却期内不该插话，实际 %+v", d)
	}
	if d.Reason != "proactive_throttled" {
		t.Errorf("reason 应为 proactive_throttled，实际 %q", d.Reason)
	}

	// 冷却期内的 @ 仍然必须应（被叫不受节流约束）
	dAt := g.Decide(c, "group:1", "小八嘎", true, judge)
	if !dAt.Allow || dAt.Reason != "activated_at" {
		t.Errorf("@ 不受主动节流限制，实际 %+v", dAt)
	}
}

// 每小时上限：达到上限后不再主动插，跨小时自动重置。
func TestDecideProactiveHourlyLimit(t *testing.T) {
	g := NewGate()
	c := newChimeCfg()
	c.ProactiveCooldownSeconds = 0 // 关掉冷却，只测上限
	c.ProactivePerHour = 2

	called := 0
	judge := func([]string, string) bool { called++; return true }

	// 前两次通过
	for i := 0; i < 2; i++ {
		if d := g.Decide(c, "group:1", "闲聊一句话", false, judge); !d.Allow {
			t.Fatalf("第 %d 次应允许：%+v", i+1, d)
		}
	}
	if called != 2 {
		t.Fatalf("应调 2 次 judge，实际 %d", called)
	}

	// 第三次达到上限 → 直接节流，不调 judge
	d := g.Decide(c, "group:1", "再来一句闲聊", false, judge)
	if called != 2 {
		t.Errorf("达到小时上限后不该再调 judge，实际 %d", called)
	}
	if d.Reason != "proactive_throttled" {
		t.Errorf("reason 应为 proactive_throttled，实际 %q", d.Reason)
	}

	// 手动把计数拨到上一小时：应重置
	g.mu.Lock()
	g.states["group:1"].proactiveHour = time.Now().Unix()/3600 - 1
	g.mu.Unlock()
	if d := g.Decide(c, "group:1", "下一个小时的闲聊", false, judge); !d.Allow {
		t.Errorf("跨小时后应重新允许，实际 %+v", d)
	}
}

// no_proactive=true：只回 @ 和明确召唤，普通消息完全不判定（纯规则模式）。
func TestDecideNoProactiveSkipsJudge(t *testing.T) {
	g := NewGate()
	c := newChimeCfg()
	c.NoProactive = true

	called := 0
	judge := func([]string, string) bool { called++; return true }

	d := g.Decide(c, "group:1", "这把我打了 20 杀", false, judge)
	if called != 0 {
		t.Errorf("no_proactive 时不该调 judge，实际 %d 次", called)
	}
	if d.Allow || d.Reason != "idle" {
		t.Errorf("应静默且 reason=idle，实际 %+v", d)
	}
}

// judge=nil（纯规则降级）：普通消息一律不插，reason 区分原因。
func TestDecideNilJudgeDegrades(t *testing.T) {
	g := NewGate()
	c := newChimeCfg()
	d := g.Decide(c, "group:1", "这把我打了 20 杀", false, nil)
	if d.Allow {
		t.Errorf("judge=nil 时不该插话，实际 %+v", d)
	}
	if d.Reason != "no_chime_rules" {
		t.Errorf("reason 应为 no_chime_rules，实际 %q", d.Reason)
	}
}

// 节流纯函数表驱动：冷却 / 上限 / 跨小时。
func TestAllowProactiveTable(t *testing.T) {
	now := time.Now()
	hour := now.Unix() / 3600
	cases := []struct {
		name string
		cfg  Config
		st   gateState
		want bool
	}{
		{
			name: "首次允许",
			cfg:  Config{ProactiveCooldownSeconds: 300, ProactivePerHour: 6},
			st:   gateState{},
			want: true,
		},
		{
			name: "冷却中拒绝",
			cfg:  Config{ProactiveCooldownSeconds: 300, ProactivePerHour: 6},
			st:   gateState{lastProactive: now.Add(-60 * time.Second), proactiveHour: hour},
			want: false,
		},
		{
			name: "冷却已过允许",
			cfg:  Config{ProactiveCooldownSeconds: 300, ProactivePerHour: 6},
			st:   gateState{lastProactive: now.Add(-301 * time.Second), proactiveHour: hour},
			want: true,
		},
		{
			name: "本小时已达上限拒绝",
			cfg:  Config{ProactiveCooldownSeconds: 0, ProactivePerHour: 6},
			st:   gateState{proactiveHour: hour, proactiveCount: 6},
			want: false,
		},
		{
			name: "跨小时后计数重置",
			cfg:  Config{ProactiveCooldownSeconds: 0, ProactivePerHour: 6},
			st:   gateState{proactiveHour: hour - 1, proactiveCount: 6},
			want: true,
		},
		{
			name: "上限为 0 表示不限",
			cfg:  Config{ProactiveCooldownSeconds: 0, ProactivePerHour: 0},
			st:   gateState{proactiveHour: hour, proactiveCount: 999},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.st // 拷贝：allowProactive 可能改计数
			if got := allowProactive(tc.cfg, &st, now); got != tc.want {
				t.Errorf("allowProactive() = %v, want %v", got, tc.want)
			}
		})
	}
}
