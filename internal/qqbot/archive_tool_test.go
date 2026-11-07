package qqbot

import (
	"strings"
	"testing"
	"time"
)

// archive 未启用时工具返回错误（宁可报错也不许编历史）。
func TestTool_search_historyDisabled(t *testing.T) {
	b := newToolTestBridgeWith(t, func(c *Config) { c.ArchiveEnabled = false })
	if b.archive != nil {
		t.Fatal("ArchiveEnabled=false 时不应创建归档")
	}
	if _, err := callTool(t, b, groupEv(), "search_history", map[string]any{"keyword": "x"}); err == nil {
		t.Error("归档未启用应返回错误")
	}
}

// 有数据：按关键词命中，输出带时间与昵称；只查当前群。
func TestTool_search_historyHit(t *testing.T) {
	b := newToolTestBridge(t)
	if b.archive == nil {
		t.Fatal("默认应启用归档")
	}
	now := time.Now().Unix()
	b.archive.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: now - 3600, GroupID: 100, UserID: 10, Nick: "甲", Text: "今天改枪码有吗"},
		{MessageID: 2, Time: now - 1800, GroupID: 100, UserID: 11, Nick: "乙", Text: "S12任务做到哪了"},
		{MessageID: 3, Time: now - 60, GroupID: 100, UserID: 10, Nick: "甲", Text: "改枪码发我"},
		// 别的群：不该被当前群查询命中
		{MessageID: 4, Time: now - 30, GroupID: 200, UserID: 12, Nick: "丙", Text: "改枪码在别的群"},
	})

	out, err := callTool(t, b, groupEv(), "search_history", map[string]any{"keyword": "改枪码"})
	if err != nil {
		t.Fatalf("工具执行失败: %v", err)
	}
	if !strings.Contains(out, "改枪码发我") || !strings.Contains(out, "今天改枪码有吗") {
		t.Errorf("应命中本群两条，实际输出：%s", out)
	}
	if strings.Contains(out, "别的群") {
		t.Errorf("不该命中其它群的记录，实际输出：%s", out)
	}
	if !strings.Contains(out, "甲") {
		t.Errorf("应带出昵称，实际输出：%s", out)
	}
}

// 按 uid 过滤。
func TestTool_search_historyByUID(t *testing.T) {
	b := newToolTestBridge(t)
	now := time.Now().Unix()
	b.archive.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: now - 100, GroupID: 100, UserID: 10, Nick: "甲", Text: "第一句"},
		{MessageID: 2, Time: now - 50, GroupID: 100, UserID: 11, Nick: "乙", Text: "第二句"},
	})
	out, err := callTool(t, b, groupEv(), "search_history", map[string]any{"uid": 11})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "第二句") {
		t.Errorf("应命中 uid=11 的记录，实际：%s", out)
	}
	if strings.Contains(out, "第一句") {
		t.Errorf("不该命中 uid=10 的记录，实际：%s", out)
	}
}

// 无命中返回固定话术（不让模型自由发挥成"我查到了…"）。
func TestTool_search_historyMiss(t *testing.T) {
	b := newToolTestBridge(t)
	now := time.Now().Unix()
	b.archive.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: now - 100, GroupID: 100, UserID: 10, Nick: "甲", Text: "完全无关的内容"},
	})
	out, err := callTool(t, b, groupEv(), "search_history", map[string]any{"keyword": "不存在的关键词"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "没查到") {
		t.Errorf("无命中应返回「没查到相关记录」，实际：%s", out)
	}
}

// days 默认 7 天：更早的记录不该被查到。
func TestTool_search_historyDefaultWindow(t *testing.T) {
	b := newToolTestBridge(t)
	now := time.Now()
	b.archive.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: now.AddDate(0, 0, -30).Unix(), GroupID: 100, UserID: 10, Nick: "甲", Text: "很久以前说过改枪"},
		{MessageID: 2, Time: now.AddDate(0, 0, -1).Unix(), GroupID: 100, UserID: 10, Nick: "甲", Text: "昨天说过改枪"},
	})
	out, err := callTool(t, b, groupEv(), "search_history", map[string]any{"keyword": "改枪"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "昨天说过改枪") {
		t.Errorf("应命中 1 天前的记录，实际：%s", out)
	}
	if strings.Contains(out, "很久以前说过改枪") {
		t.Errorf("默认 7 天窗口不该命中 30 天前的记录，实际：%s", out)
	}
}

// 超长单条会被截断，避免一次工具返回把上下文撑爆。
func TestTool_search_historyTruncatesLongText(t *testing.T) {
	b := newToolTestBridge(t)
	long := strings.Repeat("长", 200)
	b.archive.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: time.Now().Unix(), GroupID: 100, UserID: 10, Nick: "甲", Text: long},
	})
	out, err := callTool(t, b, groupEv(), "search_history", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > 200 {
		t.Errorf("单条应截断到 60 字，输出长度 %d", len([]rune(out)))
	}
	if !strings.Contains(out, "…") {
		t.Errorf("截断应有省略号，实际：%s", out)
	}
}

// groupEv 造一个群聊事件（search_history 只查当前群）。
func groupEv() *Event {
	return &Event{MessageType: "group", GroupID: 100, UserID: 1, SelfID: 2}
}
