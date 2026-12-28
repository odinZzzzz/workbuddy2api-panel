// sticky_keepbinding_test.go 锁定「一个会话钉死一个号」的校验口径：
//
// 冷却 / 熔断 / 6004 模型限额 / 积分保底都是**有到期时刻的临时状态**，到点自动恢复。
// 把它们当作「绑定失效」就会在号一冷却时立刻把会话改绑，而上游 prompt cache 的整个
// 前缀随之作废——下一次请求全量重算。所以校验集只排除「不随时间自愈」的禁用/暂停，
// 临时状态一律保留绑定，由 PickByUIDForModelReason 返回 cooling/floor 让 handler
// 只回落这一单。
package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestStickyValidationKeepsCoolingAccount 账号处于软冷却时，必须仍在粘性校验集里。
func TestStickyValidationKeepsCoolingAccount(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "a", AccessToken: "at-a", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "b", AccessToken: "at-b", ExpiresAt: 9999999999})
	p.SetCredits("a", 1000, 0)
	p.SetCredits("b", 1000, 0)
	p.Cooldown("a", CoolSoft, time.Hour, "test soft cooldown")

	uids := p.StickyAvailableUIDsForModel("glm-5.2")
	found := map[string]bool{}
	for _, u := range uids {
		found[u] = true
	}
	if !found["a"] {
		t.Fatalf("冷却中的号必须仍在粘性校验集（否则一冷却就改绑）: %v", uids)
	}
	// 对照：分配口径（AvailableForModel）里它应该缺席——分配阶段不该挑冷却号。
	alloc := p.AvailableUIDsForModel("glm-5.2")
	for _, u := range alloc {
		if u == "a" {
			t.Fatalf("分配口径不该包含冷却号 a: %v", alloc)
		}
	}
}

// TestStickyValidationDropsDisabledAccount 禁用/暂停是永久状态（要人工 revive），
// 必须从校验集里剔除，让绑定失效。
func TestStickyValidationDropsDisabledAccount(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "a", AccessToken: "at-a", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "b", AccessToken: "at-b", ExpiresAt: 9999999999})
	p.SetCredits("a", 1000, 0)
	p.SetCredits("b", 1000, 0)
	p.Disable("a", "test disabled")

	for _, u := range p.StickyAvailableUIDsForModel("glm-5.2") {
		if u == "a" {
			t.Fatal("被禁用的号必须从粘性校验集移除")
		}
	}
	if p.Pause("b") {
		_ = p.Pause("b") // 幂等
	}
	for _, u := range p.StickyAvailableUIDsForModel("glm-5.2") {
		if u == "b" {
			t.Fatal("被暂停的号必须从粘性校验集移除")
		}
	}
}

// TestPickByUIDReasonDistinguishesCoolingFromDisabled reason 必须能让 handler 区分
// 「保留绑定」与「必须解绑」：冷却 → cooling，禁用 → disabled，不在池 → missing。
func TestPickByUIDReasonDistinguishesCoolingFromDisabled(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "cool", AccessToken: "at-cool", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "off", AccessToken: "at-off", ExpiresAt: 9999999999})
	p.SetCredits("cool", 1000, 0)
	p.SetCredits("off", 1000, 0)

	p.Cooldown("cool", CoolSoft, time.Hour, "test cooling")
	if a, reason := p.PickByUIDForModelReason("cool", "glm-5.2"); a != nil || reason != StickyCooling {
		t.Fatalf("冷却号应返回 (%v, %q)，实际 (%v, %q)", nil, StickyCooling, a, reason)
	}

	p.Disable("off", "test disable")
	if a, reason := p.PickByUIDForModelReason("off", "glm-5.2"); a != nil || reason != StickyDisabled {
		t.Fatalf("禁用号应返回 (%v, %q)，实际 (%v, %q)", nil, StickyDisabled, a, reason)
	}

	if a, reason := p.PickByUIDForModelReason("ghost", "glm-5.2"); a != nil || reason != StickyMiss {
		t.Fatalf("不存在的号应返回 (%v, %q)，实际 (%v, %q)", nil, StickyMiss, a, reason)
	}
}

// TestStickyValidationKeepsFloorBlockedAccount 积分保底触底也必须保留绑定：
// 绑定只按会话键存（不分模型），因收费模型触底就解绑会连带丢掉免费模型的绑定。
func TestStickyValidationKeepsFloorBlockedAccount(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "poor", AccessToken: "at-poor", ExpiresAt: 9999999999})
	p.SetCredits("poor", 30, 0)
	p.SetCreditFloor(100)
	p.NoteModelCost("poor", "paid-model", 2.9, 1000)

	found := false
	for _, u := range p.StickyAvailableUIDsForModel("paid-model") {
		if u == "poor" {
			found = true
		}
	}
	if !found {
		t.Fatal("积分保底触底的号必须仍在粘性校验集（否则免费模型也会丢绑定）")
	}
	if a, reason := p.PickByUIDForModelReason("poor", "paid-model"); a != nil || reason != StickyFloor {
		t.Fatalf("触底+收费应返回 (nil, %q)，实际 (%v, %q)", StickyFloor, a, reason)
	}
}

var _ = auth.Auth{} // 保持 import 与同包其它测试一致（避免未来删用例时的空 import）
