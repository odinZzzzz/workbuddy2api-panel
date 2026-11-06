package qqbot

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// 默认（notesPerUser=0）保留全部原话，不再截断到 5 条。
func TestNotesKeepAllByDefault(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 0)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(8001)
	const n = 12
	for i := 0; i < n; i++ {
		m.Observe(uid, "u", fmt.Sprintf("第%d句", i))
	}
	um, _ := m.Lookup(uid)
	if len(um.Notes) != n {
		t.Errorf("应保留全部 %d 条，实际 %d 条", n, len(um.Notes))
	}
	if len(um.NoteTimes) != n {
		t.Errorf("时间戳应与原话一一对应，实际 %d 条", len(um.NoteTimes))
	}
}

// 存储留全部，但 Describe 只注入最近 notesForPrompt 条（system 每轮都进）。
func TestDescribeOnlyInjectsRecentNotes(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 0)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(8002)
	const n = 12
	for i := 0; i < n; i++ {
		m.Observe(uid, "u", fmt.Sprintf("第%d句", i))
	}
	desc := m.Describe(uid)
	if !strings.Contains(desc, "第11句") {
		t.Errorf("应含最近一句，描述：%s", desc)
	}
	if strings.Contains(desc, "第0句") {
		t.Errorf("不该注入最早的原话（只取最近 %d 条），描述：%s", notesForPrompt, desc)
	}
	// 注入条数应恰为 notesForPrompt
	if got := strings.Count(desc, "句」"); got != notesForPrompt {
		t.Errorf("注入原话条数 = %d, want %d", got, notesForPrompt)
	}
}

// 显式配置 N>0 时按 N 截断（保留旧行为可选）。
func TestNotesExplicitLimit(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 3)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(8003)
	for i := 0; i < 10; i++ {
		m.Observe(uid, "u", fmt.Sprintf("第%d句", i))
	}
	um, _ := m.Lookup(uid)
	if len(um.Notes) != 3 {
		t.Errorf("显式配置 3 时应只留 3 条，实际 %d", len(um.Notes))
	}
}

// 即便配置成"保留全部"，也有硬上限兜底，防止 users.json 无限增长。
func TestNotesStoreCap(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMemory(dir+"/users.json", 0)
	if err != nil {
		t.Fatal(err)
	}
	const uid = int64(8004)
	// 直接灌满到上限（走 Observe 太慢，这里验证裁剪逻辑的边界）
	um := &UserMemory{UID: uid}
	for i := 0; i < notesStoreMax+20; i++ {
		um.Notes = append(um.Notes, fmt.Sprintf("n%d", i))
		um.NoteTimes = append(um.NoteTimes, time.Now())
	}
	m.mu.Lock()
	m.users[uid] = um
	m.mu.Unlock()
	// 触发一次 Observe，让裁剪逻辑跑起来
	m.Observe(uid, "u", "触发裁剪")
	got, _ := m.Lookup(uid)
	if len(got.Notes) > notesStoreMax {
		t.Errorf("存储上限应 ≤%d，实际 %d", notesStoreMax, len(got.Notes))
	}
	if len(got.NoteTimes) != len(got.Notes) {
		t.Errorf("裁剪后时间戳应与原话等长：notes=%d times=%d", len(got.Notes), len(got.NoteTimes))
	}
}
