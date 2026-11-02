package qqbot

// live_memory_test.go 「活记忆」的时间维度：相对时间、作息推断、带时间戳的原话。

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestRelTime(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.Local)
	cases := []struct {
		ago  time.Duration
		want string
	}{
		{30 * time.Second, "刚刚"},
		{5 * time.Minute, "5 分钟前"},
		{3 * time.Hour, "3 小时前"},
		{2 * 24 * time.Hour, "2 天前"},
		{60 * 24 * time.Hour, "2026-09-04"},
	}
	for _, c := range cases {
		if got := relTime(now.Add(-c.ago), now); got != c.want {
			t.Errorf("relTime(-%v) = %q, want %q", c.ago, got, c.want)
		}
	}
}

func TestClockLabel(t *testing.T) {
	cases := map[int]string{
		2: "凌晨 2 点", 7: "早上 7 点", 10: "上午 10 点",
		13: "中午 13 点", 16: "下午 16 点", 20: "晚上 20 点", 23: "深夜 23 点",
	}
	for h, want := range cases {
		tm := time.Date(2026, 11, 3, h, 0, 0, 0, time.Local)
		if got := clockLabel(tm); got != want {
			t.Errorf("clockLabel(%d 点) = %q, want %q", h, got, want)
		}
	}
}

func TestActivePattern(t *testing.T) {
	// 样本不足：不下结论
	u := &UserMemory{UID: 1}
	u.HourHist[2]++
	if got := u.ActivePattern(); got != "" {
		t.Errorf("样本 <3 应返回空，实际 %q", got)
	}

	// 夜猫子：0-6 点为主
	night := &UserMemory{UID: 2}
	for i := 0; i < 8; i++ {
		night.HourHist[1+i%4]++
	}
	if got := night.ActivePattern(); !strings.Contains(got, "夜猫子") {
		t.Errorf("夜间为主应判夜猫子，实际 %q", got)
	}

	// 早起型：6-12 点为主
	morning := &UserMemory{UID: 3}
	for i := 0; i < 8; i++ {
		morning.HourHist[7+i%3]++
	}
	if got := morning.ActivePattern(); !strings.Contains(got, "早起型") {
		t.Errorf("上午为主应判早起型，实际 %q", got)
	}
}

// Describe 必须带上时间信息（这是 live memory 的核心）。
func TestDescribeHasTime(t *testing.T) {
	m, _ := OpenMemory("", 5)
	m.Observe(1001, "小明", "今天好累")
	// 手动把时间拨到 3 小时前，验证相对时间
	m.mu.Lock()
	m.users[1001].LastSeen = time.Now().Add(-3 * time.Hour)
	if len(m.users[1001].NoteTimes) > 0 {
		m.users[1001].NoteTimes[0] = time.Now().Add(-3 * time.Hour)
	}
	m.mu.Unlock()

	d := m.Describe(1001)
	t.Logf("Describe: %s", d)
	for _, want := range []string{"【记忆】小明", "第 1 次说话", "上次说话", "小时前", "今天好累"} {
		if !strings.Contains(d, want) {
			t.Errorf("描述缺少 %q:\n%s", want, d)
		}
	}
}

// 原话时间戳要跟着 Notes 一起裁，不能错位。
func TestNoteTimesAlign(t *testing.T) {
	m, _ := OpenMemory("", 2) // 只留 2 句
	for i := 0; i < 5; i++ {
		m.Observe(1, "x", "第"+string(rune('1'+i))+"句")
	}
	m.mu.Lock()
	u := m.users[1]
	n, tn := len(u.Notes), len(u.NoteTimes)
	m.mu.Unlock()
	if n != 2 {
		t.Fatalf("Notes 应裁到 2 句，实际 %d", n)
	}
	if tn != n {
		t.Errorf("NoteTimes(%d) 应与 Notes(%d) 等长", tn, n)
	}
}

func TestAddTrait(t *testing.T) {
	m, _ := OpenMemory("", 5)
	m.AddTrait(1, "夜猫子")
	m.AddTrait(1, "夜猫子") // 重复应去重
	m.AddTrait(1, "爱问配置")
	m.mu.Lock()
	got := append([]string(nil), m.users[1].Traits...)
	m.mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("去重后应有 2 个，实际 %v", got)
	}
	// 上限 6 个
	for i := 0; i < 10; i++ {
		m.AddTrait(1, "标签"+string(rune('a'+i)))
	}
	m.mu.Lock()
	n := len(m.users[1].Traits)
	m.mu.Unlock()
	if n > 6 {
		t.Errorf("Traits 应限 6 个，实际 %d", n)
	}
	// 出现在 Describe 里
	d := m.Describe(1)
	if !strings.Contains(d, "特点：") {
		t.Errorf("Describe 应输出特点:\n%s", d)
	}
}

// 旧数据（没有新字段）要能正常读，不能报错。
func TestMemoryBackwardCompatible(t *testing.T) {
	old := `{"version":1,"users":[{"uid":7,"nick":"老数据","count":3,"notes":["旧话"]}]}`
	dir := t.TempDir()
	path := dir + "/m.json"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := OpenMemory(path, 5)
	if err != nil {
		t.Fatalf("旧数据应能读: %v", err)
	}
	d := m.Describe(7)
	if !strings.Contains(d, "老数据") {
		t.Errorf("旧数据应可描述:\n%s", d)
	}
	// 旧数据没有时间戳，不应 panic，也不该编时间
	if strings.Contains(d, "上次说话") {
		t.Errorf("没有 LastSeen 就不该说上次说话:\n%s", d)
	}
}
