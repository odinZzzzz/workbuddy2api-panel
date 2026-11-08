package qqbot

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 投递必须非阻塞：队列灌满 + 再多投 100 条，也不能卡住调用方。
// 这是硬要求——归档慢绝不能拖慢 /onebot 的消息处理。
func TestArchiveObserveEventNonBlocking(t *testing.T) {
	a, err := OpenArchive("", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	// 不启动 worker：队列会被灌满，验证"满了也不阻塞"
	start := time.Now()
	for i := 0; i < archiveQueueSize+100; i++ {
		a.ObserveEvent(&Event{
			MessageID:  int64(i + 1),
			UserID:     1,
			GroupID:    100,
			RawMessage: "内容",
			Time:       time.Now().Unix(),
		})
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Errorf("投递 %d 条耗时 %v，说明发生了阻塞", archiveQueueSize+100, elapsed)
	}
	if a.Dropped() == 0 {
		t.Error("队列满后应统计丢弃数（dropped 仍为 0）")
	}
}

// 异步落盘：投递后 worker 消费并写入，最终 Count 正确。
func TestArchiveObserveEventAsync(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenArchive(filepath.Join(dir, "a.jsonl"), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	go a.consume()
	defer a.Close()

	now := time.Now().Unix()
	for i := 0; i < 10; i++ {
		a.ObserveEvent(&Event{
			MessageID:  int64(i + 1),
			UserID:     10,
			GroupID:    100,
			RawMessage: "第几条",
			Time:       now + int64(i),
		})
	}
	// 等 worker 批量落盘（500ms ticker 或攒满 64 条）
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Count() == 10 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := a.Count(); got != 10 {
		t.Errorf("worker 应消费 10 条，实际 %d", got)
	}
}

// 事件缺 time 字段时回落本地时间（别把这条丢了）。
func TestArchiveObserveEventFallsBackToNow(t *testing.T) {
	a, err := OpenArchive("", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	go a.consume()
	defer a.Close()

	before := time.Now().Unix()
	a.ObserveEvent(&Event{MessageID: 99, UserID: 1, GroupID: 100, RawMessage: "没带 time"})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Count() > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	recs := a.Query(ArchiveQuery{Limit: 1})
	if len(recs) != 1 {
		t.Fatalf("应归档 1 条，实际 %d", len(recs))
	}
	if recs[0].Time < before {
		t.Errorf("缺 time 时应回落本地时间，实际 %d < %d", recs[0].Time, before)
	}
}

// Close 后继续投递不 panic（优雅退出期间的竞态保护）。
func TestArchiveObserveAfterClose(t *testing.T) {
	a, err := OpenArchive("", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	// 关闭后再投：应静默丢弃，不能 panic（send on closed channel）
	a.ObserveEvent(&Event{MessageID: 1, UserID: 1, RawMessage: "x"})
	a.Close() // 重复 Close 也应安全
}

// 私聊查询必须隔离：不能把群聊内容带进私聊（隐私问题，不只是体验）。
func TestArchiveQueryPrivateOnly(t *testing.T) {
	a, err := OpenArchive("", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	a.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: now, GroupID: 0, UserID: 10, Nick: "甲", Text: "私聊说的话"},
		{MessageID: 2, Time: now + 1, GroupID: 100, UserID: 10, Nick: "甲", Text: "群里说的话"},
		{MessageID: 3, Time: now + 2, GroupID: 200, UserID: 11, Nick: "乙", Text: "别的群说的话"},
	})
	got := a.Query(ArchiveQuery{PrivateOnly: true, Limit: 10})
	if len(got) != 1 {
		t.Fatalf("私聊查询应只命中 1 条，实际 %d: %+v", len(got), got)
	}
	if got[0].MessageID != 1 {
		t.Errorf("应命中私聊那条（id=1），实际 id=%d", got[0].MessageID)
	}
	// 不设 PrivateOnly 时仍能查到全部（面板/运维视角）
	if all := a.Query(ArchiveQuery{Limit: 10}); len(all) != 3 {
		t.Errorf("不限时应查到 3 条，实际 %d", len(all))
	}
}

// search_history 在私聊会话里必须只返回私聊记录。
func TestTool_search_historyPrivateIsolation(t *testing.T) {
	b := newToolTestBridge(t)
	now := time.Now().Unix()
	b.archive.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: now, GroupID: 0, UserID: 10, Nick: "甲", Text: "私聊提到改枪"},
		{MessageID: 2, Time: now + 1, GroupID: 100, UserID: 10, Nick: "甲", Text: "群里提到改枪"},
	})
	// 私聊事件：MessageType=private，GroupID=0
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}
	out, err := callTool(t, b, ev, "search_history", map[string]any{"keyword": "改枪"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "私聊提到改枪") {
		t.Errorf("应命中私聊记录，实际：%s", out)
	}
	if strings.Contains(out, "群里提到改枪") {
		t.Errorf("私聊里不该带出群聊内容（隐私），实际：%s", out)
	}
}
