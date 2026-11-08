package qqbot

import (
	"testing"
	"time"
)

// recheck_test.go —— 发送前二次分析。
//
// 需求（2026-11-08）：回复生成期间若又收到消息，发之前再判一次"这话还合适吗"。

// 生成期间的新消息要能按时间取出来（只取之后到达的）。
func TestGateMessagesSince(t *testing.T) {
	g := NewGate()
	c := newChimeCfg()
	c.NoProactive = true // 只关心消息记录，不关心是否激活

	// Arrange：先灌两条，记下基准时间，再灌一条
	g.Decide(c, "group:1", "第一条", false, nil)
	time.Sleep(15 * time.Millisecond)
	cut := time.Now()
	time.Sleep(15 * time.Millisecond)
	g.Decide(c, "group:1", "第二条", false, nil)

	// Act
	got := g.MessagesSince("group:1", cut)

	// Assert：只应有"第二条"
	if len(got) != 1 || got[0] != "第二条" {
		t.Errorf("MessagesSince 应只返回基准时间之后的消息，实际 %v", got)
	}
}

// 未知房间返回空（不能 panic）。
func TestGateMessagesSinceUnknownKey(t *testing.T) {
	g := NewGate()
	if got := g.MessagesSince("group:404", time.Now()); len(got) != 0 {
		t.Errorf("未知房间应返回空，实际 %v", got)
	}
}

// 提前返回的三个条件都不能触发模型调用（安静时零成本、数据类不重判、可关）。
func TestStillFitsShortCircuits(t *testing.T) {
	b := newToolTestBridge(t)

	cases := []struct {
		name    string
		answer  string
		fresh   []string
		disable bool
	}{
		{name: "没有新消息", answer: "在。", fresh: nil},
		{name: "含分享码不重判", answer: "码是 6LQTRLO049H3TLFD", fresh: []string{"别人说了一句话"}},
		{name: "配置关闭", answer: "在。", fresh: []string{"别人又说了一句"}, disable: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.disable {
				// cfg() 返回副本，改不了；这里直接换配置指针外的判断——
				// 用 cfgNoRecheck 构造一个关掉开关的桥。
				cfg := Default()
				cfg.RecheckEnabled = false
				cfg.MemoryFile = ""
				cfg.ArchiveEnabled = false
				cfg.ProfileEnabled = false
				b2 := New(cfg)
				if !b2.stillFits(tc.answer, tc.fresh) {
					t.Error("recheck_enabled=false 时应直接照发")
				}
				return
			}
			if !b.stillFits(tc.answer, tc.fresh) {
				t.Errorf("%s：应直接照发（不该丢回复）", tc.name)
			}
		})
	}
}

// 判词解析：发/不发都容错，「不发」不能被当成「发」；解析不了按照发。
func TestParseRecheckVerdict(t *testing.T) {
	cases := map[string]bool{
		"发":         true,
		"发。":        true,
		"可以":        true,
		"send":      true,
		"不发":        false,
		"不发，已经有人答了": false,
		"别发":        false,
		"否":         false,
		"":          true, // 空按照发（别吞回复）
		"说不好":       true, // 解析不了按照发
	}
	for ans, want := range cases {
		if got := parseRecheckVerdict(ans); got != want {
			t.Errorf("parseRecheckVerdict(%q) = %v, want %v", ans, got, want)
		}
	}
}
