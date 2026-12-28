package server

import (
	"context"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// 一个请求只给一份等位预算；跨域、换号和修复重发不重复等待。
var (
	stickyStep       = 40 * time.Millisecond
	stickyWaitBudget = 500 * time.Millisecond
)

type slotBudget struct{ waited time.Duration }

func (b *slotBudget) wait(ctx context.Context) bool {
	remaining := stickyWaitBudget - b.waited
	if remaining <= 0 || ctx.Err() != nil {
		return false
	}
	start := time.Now()
	ok := sleepCtx(ctx, min(stickyStep, remaining))
	b.waited += time.Since(start)
	return ok
}

func (b *slotBudget) sticky(ctx context.Context, p *pool.Pool, uid, model string) (*auth.Auth, string) {
	for ctx.Err() == nil {
		a, reason := p.TakeByUIDForModel(uid, model)
		if reason != pool.StickyBusy || !b.wait(ctx) {
			return a, reason
		}
	}
	return nil, pool.StickyBusy
}

// 先找可以立即承接的域。只有至少一个合格账号因满载受阻才等，不占用轮转次数。
func (b *slotBudget) take(ctx context.Context, p *pool.Pool, tried map[string]bool, model string, realms []string) (a *auth.Auth, realm string, busy bool) {
	for ctx.Err() == nil {
		busy = false
		for _, realm = range realms {
			candidate, full := p.TakeForRealm(tried, model, realm)
			if candidate != nil {
				return candidate, realm, false
			}
			busy = busy || full
		}
		if !busy || !b.wait(ctx) {
			break
		}
	}
	return nil, realm, busy
}
