package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// waitDone 等待 fn 返回；超时即失败。用于断言「goroutine 内 panic 被 recover 后
// 调用方仍能正常收尾」——没有 recover 时，goroutine 里的 panic 会直接崩掉整个
// 测试进程（REVIEW.md 待办 #3）。
func waitDone(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: 未在 2s 内返回（goroutine panic 可能未被 recover）", what)
	}
}

// TestRunBatchRecoversTaskPanic 任务族 goroutine panic 不得带崩进程。
// nil Pool 会让 RunCheckinNow 在 s.cfg.Pool.List() 处 panic——正是要 recover 的场景。
func TestRunBatchRecoversTaskPanic(t *testing.T) {
	s := New(Config{})
	waitDone(t, "runBatch", func() {
		s.runBatch(context.Background(), []taskKind{taskCheckin})
	})
}

// TestBalanceRefreshRecoversAccountPanic 单账号余额刷新 goroutine panic 不得带崩进程。
func TestBalanceRefreshRecoversAccountPanic(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	s := New(Config{Pool: p}) // Upstream=nil → refreshBalanceOne 内 panic
	waitDone(t, "RunBalanceRefreshNow", s.RunBalanceRefreshNow)
}

// TestRetryWorkerRecoversPanic 补跑循环 goroutine panic 不得带崩进程。
func TestRetryWorkerRecoversPanic(t *testing.T) {
	s := New(Config{})
	s.retries = []retryItem{{uid: "u1", op: retryCheckin, dueAt: time.Now().Add(-time.Second)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartRetryWorker(ctx)
	// 给到期项一次补跑机会：会在 nil Pool 处 panic 并被 recover；未 recover 则进程崩溃。
	time.Sleep(150 * time.Millisecond)
}

// TestBalanceLoopRecoversPanic 余额后台循环 goroutine panic 不得带崩进程。
func TestBalanceLoopRecoversPanic(t *testing.T) {
	s := New(Config{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartBalanceRefresh(ctx, 5*time.Millisecond)
	// 让首轮 tick 触发（会在 nil Pool 处 panic 并被 recover）；未 recover 则进程崩溃。
	time.Sleep(80 * time.Millisecond)
}
