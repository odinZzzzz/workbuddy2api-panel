// handler_sticky_atomic_test.go 粘性取号的**原子性**回归：
//
// 背景（2026-11-16 实测）：同一 conversation_id 串行 6 次落到 2 个账号、并发 6 次落到
// 4 个账号，prompt cache 命中率被切成锯齿。根因是 Pick 与 Acquire 原本是调用方分开做的
// 两步：Pick 判定"未满"拿到号 → 名额被同号的其他并发请求抢走 → Acquire 失败 →
// 调用方按"被抢"解绑。一次拥塞被升级成"这个会话换号"，上游前缀全部作废。
//
// 修法：把 Acquire 收进 stickyTakeWithWait 的重试循环，抢不到名额等价于"在途占满"，
// 退避重试**同一个号**；名额被抢不再触发解绑。
package server

import (
	"context"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
)

// 保留原测试的三返回值约定，实际取号走生产代码，额外占位断言核实租约确实生效。
func (h *Handler) stickyTakeWithWait(ctx context.Context, uid, model string) (*auth.Auth, string, bool) {
	var budget slotBudget
	a, reason := budget.sticky(ctx, h.cfg.Pool, uid, model)
	return a, reason, a != nil
}

// withShortStickyWait 临时缩短粘性等待预算。
// 生产值不动：只在测试期间生效，函数返回时还原。
func withShortStickyWait(t *testing.T, d time.Duration) {
	t.Helper()
	oldBudget, oldStep := stickyWaitBudget, stickyStep
	stickyWaitBudget, stickyStep = d, 10*time.Millisecond
	t.Cleanup(func() { stickyWaitBudget, stickyStep = oldBudget, oldStep })
}

// TestStickyTakeWithWaitAcquiresSlotAtomically 取到号的那一刻，在途名额必须已经被占住。
// 这是"Pick 与 Acquire 原子化"的直接断言：返回 acquired=true 就说明名额已拿到，
// 调用方不得再 Acquire 一次（否则自撞自己的名额）。
func TestStickyTakeWithWaitAcquiresSlotAtomically(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "A", AccessToken: "at", ExpiresAt: 9999999999})
	p.SetMaxInFlight(1)
	h := NewHandler(Config{Pool: p})

	acct, reason, acquired := h.stickyTakeWithWait(context.Background(), "A", "m")
	if acct == nil || !acquired {
		t.Fatalf("应取到号并占住名额: acct=%v reason=%q acquired=%v", acct, reason, acquired)
	}
	if acct.UID != "A" {
		t.Fatalf("应取到绑定的 A，实际 %q", acct.UID)
	}
	// 名额已被占：名额上限 1，再抢必须失败。
	if p.Acquire("A") {
		t.Fatal("stickyTakeWithWait 已占名额，第二次 Acquire 必须失败（否则名额被重复占用）")
	}
	p.Release("A")
	if !p.Acquire("A") {
		t.Fatal("释放后应能重新占名额")
	}
	p.Release("A")
}

// TestStickyTakeWithWaitRetriesInsteadOfGivingUp 名额被别人占满时，必须在预算内
// 反复重试**同一个号**，而不是立刻放弃让调用方改绑。
// 断言两件事：①确实等过（不是立即返回）；②名额一释放就拿到同一个号。
func TestStickyTakeWithWaitRetriesInsteadOfGivingUp(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "A", AccessToken: "at", ExpiresAt: 9999999999})
	p.SetMaxInFlight(1)
	h := NewHandler(Config{Pool: p})

	if !p.Acquire("A") {
		t.Fatal("预占名额失败")
	}
	// 250ms 后释放，模拟"同号的并发请求跑完"。
	time.AfterFunc(250*time.Millisecond, func() { p.Release("A") })

	start := time.Now()
	acct, reason, acquired := h.stickyTakeWithWait(context.Background(), "A", "m")
	waited := time.Since(start)

	if acct == nil || !acquired {
		t.Fatalf("名额释放后应拿到号，实际 reason=%q acquired=%v（等待 %v）", reason, acquired, waited)
	}
	if acct.UID != "A" {
		t.Fatalf("必须重试同一个号 A，实际改到了 %q", acct.UID)
	}
	if waited < 200*time.Millisecond {
		t.Fatalf("应真的等待过（名额 250ms 后才释放），实际只等了 %v", waited)
	}
	p.Release("A")
}

// TestStickyTakeWithWaitBusyKeepsBinding 等到预算耗尽仍是满载 → 返回 StickyBusy，
// 且**会话绑定必须原样保留**。这是"不频繁切号"的底线：
// 本次请求可以让出去，但下一个请求还得回到同一个号上，缓存前缀才复用得上。
func TestStickyTakeWithWaitBusyKeepsBinding(t *testing.T) {
	withShortStickyWait(t, 150*time.Millisecond)

	p := testPoolWith(&auth.Auth{UID: "A", AccessToken: "at", ExpiresAt: 9999999999})
	p.SetMaxInFlight(1)
	r := session.New(session.Config{
		TTL:                     time.Hour,
		Available:               func() []string { return []string{"A"} },
		AvailableForModel:       func(string) []string { return []string{"A"} },
		StickyAvailableForModel: func(string) []string { return []string{"A"} },
	})
	h := NewHandler(Config{Pool: p, Session: r})
	r.Bind("sess", "A")

	if !p.Acquire("A") {
		t.Fatal("预占名额失败")
	}
	acct, reason, acquired := h.stickyTakeWithWait(context.Background(), "A", "m")
	if acct != nil || acquired {
		t.Fatalf("满载时应放弃本次，实际 acct=%v acquired=%v", acct, acquired)
	}
	if reason != pool.StickyBusy {
		t.Fatalf("reason=%q want %q（只有 Busy 才允许保留绑定）", reason, pool.StickyBusy)
	}
	// 绑定必须还在：下一跳继续试同一个号。
	if uid, ok := r.ResolveForModel("sess", "m"); !ok || uid != "A" {
		t.Fatalf("满载后绑定必须保留为 A，实际 uid=%q ok=%v", uid, ok)
	}
	p.Release("A")
}

// TestStickyTakeWithWaitRealUnavailableReturnsReason 账号对该模型真正不可用时
// （这里用"号不在池里"模拟：已被移除），必须立刻返回非 Busy 的 reason，
// 让调用方解绑——这种才是真该换号的情况，不能和"忙"混为一谈。
func TestStickyTakeWithWaitRealUnavailableReturnsReason(t *testing.T) {
	withShortStickyWait(t, 150*time.Millisecond)

	p := testPoolWith(&auth.Auth{UID: "A", AccessToken: "at", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p})

	start := time.Now()
	acct, reason, acquired := h.stickyTakeWithWait(context.Background(), "ghost", "m")
	waited := time.Since(start)

	if acct != nil || acquired {
		t.Fatalf("号不存在时不该取到号: acct=%v", acct)
	}
	if reason == pool.StickyBusy {
		t.Fatalf("号已移除不是 Busy，必须是可解绑的 reason，实际 %q", reason)
	}
	if waited > 100*time.Millisecond {
		t.Fatalf("真不可用应立即返回，不该退避等待，实际等了 %v", waited)
	}
}

// TestStickyTakeWithWaitCtxCancelReturns 客户端断连时立即返回，不做无意义等待。
func TestStickyTakeWithWaitCtxCancelReturns(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "A", AccessToken: "at", ExpiresAt: 9999999999})
	p.SetMaxInFlight(1)
	h := NewHandler(Config{Pool: p})
	if !p.Acquire("A") {
		t.Fatal("预占名额失败")
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(80*time.Millisecond, cancel)

	start := time.Now()
	acct, _, acquired := h.stickyTakeWithWait(ctx, "A", "m")
	waited := time.Since(start)

	if acct != nil || acquired {
		t.Fatalf("ctx 取消后不该取到号: acct=%v", acct)
	}
	if waited > time.Second {
		t.Fatalf("ctx 取消应立即返回，实际等了 %v", waited)
	}
	p.Release("A")
}
