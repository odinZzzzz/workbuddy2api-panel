package session

import (
	"testing"
	"time"
)

// TestStickyKeepsBindingWhenAccountMerelyBusy 账号只是"在途占满"时必须保持绑定。
//
// 场景：一个会话绑定在 A 上，A 因为并发请求把在途名额打满（pool.max_in_flight），
// 此时"分配池"（AvailableForModel）看不到 A，但"校验池"（StickyAvailableForModel）能看到。
// 结论：绑定必须保持——改绑会让该会话在上游的 prompt cache 前缀全部作废，
// 下一轮几十万 token 全量重算。这是缓存命中率出现锯齿断崖的机械成因。
func TestStickyKeepsBindingWhenAccountMerelyBusy(t *testing.T) {
	r := New(Config{
		TTL:                     time.Hour,
		Available:               func() []string { return []string{"A", "B"} },
		AvailableForModel:       func(string) []string { return []string{"B"} }, // A 满载 → 分配池看不到
		StickyAvailableForModel: func(string) []string { return []string{"A", "B"} },
	})
	r.Bind("sess", "A")

	got, ok := r.ResolveForModel("sess", "cn:deepseek-v4-flash")
	if !ok || got != "A" {
		t.Fatalf("账号只是忙（在途满）时必须保持绑定 A，实际 got=%q ok=%v", got, ok)
	}
	if uid, ok := r.Resolve("sess"); !ok || uid != "A" {
		t.Fatalf("绑定被意外清除: uid=%q ok=%v", uid, ok)
	}
}

// TestStickyRebindsWhenAccountTrulyUnavailable 持续不可用（冷却/熔断/禁用/模型限额/
// 积分保底/号已移除）才允许改绑——这时两个口径都不包含 A。
func TestStickyRebindsWhenAccountTrulyUnavailable(t *testing.T) {
	r := New(Config{
		TTL:                     time.Hour,
		Available:               func() []string { return []string{"B"} },
		AvailableForModel:       func(string) []string { return []string{"B"} },
		StickyAvailableForModel: func(string) []string { return []string{"B"} },
	})
	r.Bind("sess", "A")

	got, ok := r.ResolveForModel("sess", "m")
	if !ok {
		t.Fatal("池里还有 B，应当能改绑")
	}
	if got == "A" {
		t.Fatalf("A 已持续不可用，不该继续钉在它上面")
	}
}

// TestStickyValidationFallsBackToAvailableForModel 未注入粘性口径时，
// 校验行为必须与引入 StickyAvailableForModel 之前完全一致（零回归）。
func TestStickyValidationFallsBackToAvailableForModel(t *testing.T) {
	r := New(Config{
		TTL:               time.Hour,
		Available:         func() []string { return []string{"A", "B"} },
		AvailableForModel: func(string) []string { return []string{"B"} },
		// 刻意不注入 StickyAvailableForModel
	})
	r.Bind("sess", "A")

	got, ok := r.ResolveForModel("sess", "m")
	if !ok {
		t.Fatal("应能分配")
	}
	if got == "A" {
		t.Fatal("未注入粘性口径时应回落 AvailableForModel（不含 A），不应继续绑定 A")
	}
}

// TestStickyEmptyModelStillValidates model 为空串时校验口径也要生效
// （裸模型名请求走的就是这条路径）。
func TestStickyEmptyModelStillValidates(t *testing.T) {
	var askedModel string
	r := New(Config{
		TTL:               time.Hour,
		Available:         func() []string { return []string{"A", "B"} },
		AvailableForModel: func(string) []string { return []string{"B"} },
		StickyAvailableForModel: func(m string) []string {
			askedModel = m
			return []string{"A", "B"}
		},
	})
	r.Bind("sess", "A")

	if got, ok := r.ResolveForModel("sess", ""); !ok || got != "A" {
		t.Fatalf("model 为空时应保持绑定 A，实际 got=%q ok=%v", got, ok)
	}
	if askedModel != "" {
		t.Fatalf("校验池应按请求的原始 model 调用，实际收到 %q", askedModel)
	}
}
