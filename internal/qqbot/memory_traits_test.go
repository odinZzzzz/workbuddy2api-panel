package qqbot

import (
	"strings"
	"testing"
)

// deriveTraits：话量档位按阈值分档，新面孔只在说过 1~2 次时出现。
func TestDeriveTraitsVolume(t *testing.T) {
	cases := []struct {
		count int
		want  string // 空 = 期望无话量标签
	}{
		{0, ""},
		{1, "新面孔"},
		{2, "新面孔"},
		{3, ""}, // 3~49 无档位
		{49, ""},
		{50, "常客"},
		{199, "常客"},
		{200, "话痨"},
		{1000, "话痨"},
	}
	for _, c := range cases {
		u := &UserMemory{Count: c.count}
		got := u.deriveTraits()
		has := ""
		for _, g := range got {
			if g == "新面孔" || g == "常客" || g == "话痨" {
				has = g
			}
		}
		if has != c.want {
			t.Errorf("Count=%d: 话量标签 = %q, want %q (全部=%v)", c.count, has, c.want, got)
		}
	}
}

// deriveTraits：话题关键词累计 ≥2 次才归纳成特点（一次可能只是随口）。
//
// 走 Observe 全链路而不是手搓 Notes——话题统计存在 TopicHits（长期口径），
// 不依赖 Notes 环形缓冲（那个只留最近几句，会被新消息冲掉）。
func TestDeriveTraitsTopic(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 5)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(7001)
	m.Observe(uid, "u", "这把改枪怎么配")
	m.Observe(uid, "u", "改枪码发我")
	m.Observe(uid, "u", "今天密码多少")

	um, ok := m.Lookup(uid)
	if !ok {
		t.Fatal("用户应存在")
	}
	got := um.deriveTraits()
	joined := strings.Join(got, "|")
	if !strings.Contains(joined, "研究改枪") {
		t.Errorf("「改枪」累计 2 次应归纳出特点，得到 %v", got)
	}
	if strings.Contains(joined, "常问每日密码") {
		t.Errorf("「密码」只出现 1 次，不该归纳，得到 %v", got)
	}
}

// 话题统计必须扛住 Notes 裁剪：灌大量无关消息后，早期话题仍然在。
func TestDeriveTraitsTopicSurvivesNoteTrim(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 5) // 只留 5 条原话
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(7002)
	m.Observe(uid, "u", "改枪怎么配")
	m.Observe(uid, "u", "再来个改枪码")
	for i := 0; i < 30; i++ {
		m.Observe(uid, "u", "闲聊一句") // 把早期原话挤出 Notes
	}
	um, _ := m.Lookup(uid)
	joined := strings.Join(um.deriveTraits(), "|")
	if !strings.Contains(joined, "研究改枪") {
		t.Errorf("话题统计不该被 Notes 裁剪冲掉，得到 %v（Notes 已只剩闲聊）", um.deriveTraits())
	}
}

// deriveTraits：没有原话时不 panic，也不产生话题标签。
func TestDeriveTraitsNoNotes(t *testing.T) {
	u := &UserMemory{Count: 10}
	for _, g := range u.deriveTraits() {
		if strings.HasPrefix(g, "研究") || strings.HasPrefix(g, "常") {
			t.Errorf("无原话不该有话题标签，得到 %v", u.deriveTraits())
		}
	}
}

// mergeTraits：自动在前、手记在后、去重、总量限 6。
func TestMergeTraits(t *testing.T) {
	got := mergeTraits([]string{"话痨", "研究改枪"}, []string{"研究改枪", "脾气冲"})
	want := []string{"话痨", "研究改枪", "脾气冲"}
	if len(got) != len(want) {
		t.Fatalf("mergeTraits = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("位置 %d = %q, want %q（自动应在手记之前且去重）", i, got[i], want[i])
		}
	}

	// 上限 6
	many := make([]string, 10)
	for i := range many {
		many[i] = string(rune('a' + i))
	}
	if n := len(mergeTraits(many, nil)); n != 6 {
		t.Errorf("合并后应截断到 6，实际 %d", n)
	}
	// 空值/空白应被丢掉
	if got := mergeTraits([]string{"", "  "}, []string{""}); len(got) != 0 {
		t.Errorf("空白项应被丢弃，得到 %v", got)
	}
}

// Describe：自动归纳的特点必须真的出现在给 prompt 的记忆片段里
// （否则等于白算——这正是"只有 1 个用户有 traits"的修复点）。
func TestDescribeIncludesDerivedTraits(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 5)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(4242)
	// 造一个"常客 + 常聊改枪"的用户
	m.Observe(uid, "测试用户", "改枪怎么配")
	m.Observe(uid, "测试用户", "再给我个改枪码")
	for i := 0; i < 50; i++ {
		m.Observe(uid, "测试用户", "闲聊")
	}
	desc := m.Describe(uid)
	if !strings.Contains(desc, "常客") {
		t.Errorf("50 条应归纳出「常客」，描述里没有：%s", desc)
	}
	if !strings.Contains(desc, "研究改枪") {
		t.Errorf("「改枪」出现 2 次应归纳出「研究改枪」，描述里没有：%s", desc)
	}
}

// 自动特点不能把模型手记的特点挤掉（手记的语义信息更值钱）。
func TestDescribeKeepsManualTraits(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 5)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(5252)
	for i := 0; i < 60; i++ {
		m.Observe(uid, "老王", "在吗")
	}
	m.AddTrait(uid, "脾气冲")
	desc := m.Describe(uid)
	if !strings.Contains(desc, "脾气冲") {
		t.Errorf("手记特点应保留，描述：%s", desc)
	}
	if !strings.Contains(desc, "常客") {
		t.Errorf("自动特点也应在，描述：%s", desc)
	}
}
