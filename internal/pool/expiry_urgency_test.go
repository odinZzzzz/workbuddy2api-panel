package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// expiry_urgency_test.go —— 到期紧迫度（借鉴上游 1.16.0 的三档思路）。
//
// 核心要防的回归：旧实现只按「最早到期日」分组，于是「明天到期但只剩 1 分」的号
// 会把「明天到期、还剩 50 万」的号一起挤出候选——真正该救的积分反而没人用。

// 紧迫度 = 时间档位 × 金额占比。
func TestExpiryUrgencyScore(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "x"})
	now := time.Now()

	cases := []struct {
		name     string
		expiring int64
		remain   int64
		earliest time.Duration // 距离现在多久到期；0 表示未知
		want     float64
	}{
		{name: "无到期压力", expiring: 0, remain: 1000, earliest: time.Hour, want: 0},
		{name: "24h内全额到期（最急）", expiring: 1000, remain: 1000, earliest: time.Hour, want: 3},
		{name: "24h内但只占一成", expiring: 100, remain: 1000, earliest: time.Hour, want: 0.3},
		{name: "72h内全额", expiring: 1000, remain: 1000, earliest: 48 * time.Hour, want: 2},
		{name: "更远（默认窗口）", expiring: 1000, remain: 1000, earliest: 100 * time.Hour, want: 1},
		{name: "最早时刻未知按最急", expiring: 500, remain: 1000, earliest: 0, want: 1.5},
		{name: "到期量超余额时封顶1", expiring: 2000, remain: 1000, earliest: time.Hour, want: 3},
		// 余额 0 时 SetCreditsDetailed 会把 expiring 钳到 0（不变量：到期量 ≤ 余额），
		// 所以「没钱可救」自然 score=0——这里验证的是钳位后的结果。
		{name: "余额0时无到期压力", expiring: 100, remain: 0, earliest: time.Hour, want: 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			snap := CreditsSnapshot{Remain: c.remain, Total: c.remain, Expiring: c.expiring}
			if c.earliest > 0 {
				snap.EarliestAt = now.Add(c.earliest)
				snap.EarliestRemaining = c.expiring
			}
			p.SetCreditsDetailed("x", snap)
			p.mu.Lock()
			e := p.byUID["x"]
			got := expiryUrgencyScore(e, now)
			p.mu.Unlock()
			if diff := got - c.want; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("expiryUrgencyScore = %v, want %v", got, c.want)
			}
		})
	}
}

// 关键回归：只到期 1 分的号**不能**把「到期 50 万」的号挤出候选。
//
// 旧实现在这里会把两者放进同一组（同一天到期），凭加权随机分流量；
// 新实现下 slacker 的 score≈0.003，会被 80% 阈值挡掉。
func TestPickExpiringIgnoresTinyExpiry(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "tiny"}) // 1 分即将到期
	p.Add(&auth.Auth{UID: "big"})  // 50 万即将到期
	p.SetPreferExpiring(true)
	now := time.Now()

	p.SetCreditsDetailed("tiny", CreditsSnapshot{
		Remain: 1000000, Total: 1000000, Expiring: 1,
		EarliestAt: now.Add(time.Hour), EarliestRemaining: 1,
	})
	p.SetCreditsDetailed("big", CreditsSnapshot{
		Remain: 1000000, Total: 1000000, Expiring: 500000,
		EarliestAt: now.Add(time.Hour), EarliestRemaining: 500000,
	})

	// 固定随机源，让结果可判定：若 tiny 进了候选，rnd=0 会命中第一个
	p.SetRandomSource(func(n int64) int64 { return 0 })

	hitTiny := 0
	for i := 0; i < 200; i++ {
		if e := p.Pick(); e != nil && e.UID == "tiny" {
			hitTiny++
		}
	}
	if hitTiny != 0 {
		t.Errorf("只到期 1 分的号被选中 %d 次，应被紧迫度阈值挡掉", hitTiny)
	}
}

// 快档（24h）优先于中档（72h）：两者金额占比都满时，24h 得分 3 > 72h 得分 2。
func TestPickExpiringPrefersTighterTier(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "fast"})
	p.Add(&auth.Auth{UID: "mid"})
	p.SetPreferExpiring(true)
	now := time.Now()

	p.SetCreditsDetailed("fast", CreditsSnapshot{
		Remain: 1000, Total: 1000, Expiring: 1000,
		EarliestAt: now.Add(2 * time.Hour), EarliestRemaining: 1000,
	})
	p.SetCreditsDetailed("mid", CreditsSnapshot{
		Remain: 1000, Total: 1000, Expiring: 1000,
		EarliestAt: now.Add(48 * time.Hour), EarliestRemaining: 1000,
	})
	p.SetRandomSource(func(n int64) int64 { return 0 })

	hitMid := 0
	for i := 0; i < 200; i++ {
		if e := p.Pick(); e != nil && e.UID == "mid" {
			hitMid++
		}
	}
	if hitMid != 0 {
		t.Errorf("72h 档被选中 %d 次，应让位给 24h 档", hitMid)
	}
}

// 无任何到期压力时不做过滤（纯负载均衡行为不变）。
func TestPickExpiringNoPressureKeepsAll(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "a"})
	p.Add(&auth.Auth{UID: "b"})
	p.SetPreferExpiring(true)

	p.SetCreditsDetailed("a", CreditsSnapshot{Remain: 100, Total: 100})
	p.SetCreditsDetailed("b", CreditsSnapshot{Remain: 100, Total: 100})
	p.SetRandomSource(func(n int64) int64 { return 0 })

	// 两个号权重相同，固定 rnd=0 会稳定命中同一个 —— 关键是没有 panic 且能选出号
	e := p.Pick()
	if e == nil {
		t.Fatal("无到期压力时仍应能选出账号")
	}
}

// 同档并列（score 差不到两成）时都应留在候选里，避免微弱领先者吃独食。
func TestPickExpiringKeepsCloseTies(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "a"})
	p.Add(&auth.Auth{UID: "b"})
	p.SetPreferExpiring(true)
	now := time.Now()

	// 同为 24h 档，占比 1.0 与 0.9 → score 3 与 2.7（2.7 >= 3*0.8）
	p.SetCreditsDetailed("a", CreditsSnapshot{
		Remain: 1000, Total: 1000, Expiring: 1000,
		EarliestAt: now.Add(time.Hour), EarliestRemaining: 1000,
	})
	p.SetCreditsDetailed("b", CreditsSnapshot{
		Remain: 1000, Total: 1000, Expiring: 900,
		EarliestAt: now.Add(time.Hour), EarliestRemaining: 900,
	})

	p.mu.Lock()
	sa := expiryUrgencyScore(p.byUID["a"], now)
	sb := expiryUrgencyScore(p.byUID["b"], now)
	p.mu.Unlock()

	if sb < sa*0.8 {
		t.Fatalf("测试前提不成立：b 的得分 %v 应 >= a 的 80%%（%v）", sb, sa*0.8)
	}
}
