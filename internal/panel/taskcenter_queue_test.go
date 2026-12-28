package panel

import (
	"testing"
	"time"
)

// waitQueueIdle 等队列执行完成（running=false），超时失败。
func waitQueueIdle(t *testing.T, p *Panel, timeout time.Duration) []queueItem {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		q := p.queue()
		q.mu.Lock()
		running := q.running
		items := append([]queueItem(nil), q.items...)
		q.mu.Unlock()
		if !running {
			return items
		}
		if time.Now().After(deadline) {
			t.Fatalf("队列未在 %v 内完成", timeout)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestGrowthQueueRunsToCompletion(t *testing.T) {
	oldGap, oldPoll := reportGap, claimPollGap
	reportGap, claimPollGap = 0, time.Millisecond
	t.Cleanup(func() { reportGap, claimPollGap = oldGap, oldPoll })

	// chat_5 已达标（claimable）→ runGrowthQueued 直接走 runChat5（无需上报）→ 回读达标 → 自动领奖
	const chatDone = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`
	srv, _ := seqStub(t, []string{chatDone}, claim7JSON, false)
	p, _ := newAutoRunPanel(t, srv)

	started, total, seq, msg := p.startGrowthQueue(1, true)
	if !started || total != 1 || seq != 1 || msg != "" {
		t.Fatalf("startGrowthQueue: started=%v total=%d seq=%d msg=%q", started, total, seq, msg)
	}

	items := waitQueueIdle(t, p, 5*time.Second)
	if len(items) != 1 {
		t.Fatalf("items=%d", len(items))
	}
	it := items[0]
	if it.UID != "u1" || it.Code != "chat_5" || it.Kind != "growth" {
		t.Errorf("item 基本字段: %+v", it)
	}
	if it.Status != "done" {
		t.Errorf("item 应 done: %+v", it)
	}
	if !containsAll(it.Message, "自动领奖 +7 分 +3 能", "进度 5/5") {
		t.Errorf("message=%q", it.Message)
	}
}

func TestGrowthQueueSkippedWhenLocked(t *testing.T) {
	oldGap, oldPoll := reportGap, claimPollGap
	reportGap, claimPollGap = 0, time.Millisecond
	t.Cleanup(func() { reportGap, claimPollGap = oldGap, oldPoll })

	const chatDone = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`
	srv, _ := seqStub(t, []string{chatDone}, claim7JSON, false)
	p, _ := newAutoRunPanel(t, srv)

	// 预先占住账号任务锁 → runQueueItems 的 tryLockAccount 失败 → 条目 skipped
	if !p.tryLockAccount("u1") {
		t.Fatal("应能获取账号锁")
	}
	started, total, _, _ := p.startGrowthQueue(1, true)
	if !started || total != 1 {
		t.Fatalf("started=%v total=%d", started, total)
	}
	items := waitQueueIdle(t, p, 5*time.Second)
	p.unlockAccount("u1")
	if len(items) != 1 || items[0].Status != "skipped" {
		t.Fatalf("应 skipped: %+v", items)
	}
	if !containsAll(items[0].Message, "有其它任务动作在执行") {
		t.Errorf("message=%q", items[0].Message)
	}
}
