package qqbot

import (
	"log"
	"time"
)

// selfthink.go —— 定时自省：没人找它的时候，自己找件有价值的事研究到底。
//
// 为什么要有这个：用户要的是「散养在手机里」。只被动应答的话，它的知识库
// 永远停在"别人问过的那点东西"上——没人问就永远不学。每小时给一段独处时间，
// 自己翻群聊、翻知识库、查资料、试命令、存卡片，这才是活物该有的样子。
//
// 三条边界（都不是限制它思考，是防止它把自己玩成噪音源）：
//  1. **用户优先**：busy 为真就跳过这一轮，独立思考再重要也不能让人等
//  2. **不发声**：silent 模式，没有中途播报、不往任何会话发消息
//  3. **有硬顶**：轮数和时间都有上限，跑不完就收尾，下一小时再来
//
// 产物只有两样：知识库卡片（remember_solution）和日志。

const selfThinkPrompt = `现在没人找你，你有空。

自己找件值得弄清楚的事，研究到底：
- 翻翻最近群里的对话，有没有你当时答不上来、或者明显没讲透的问题
- 翻翻你的知识库，有没有过时了、或者缺一块的地方
- 或者你自己一直好奇的东西

要求：
- 用 run_shell / web_search 真的去查、去试，别坐着空想
- 有结论就 remember_solution 存成卡片，写清楚步骤和坑，下次能照着做
- 没结论也算数，把"试过什么、为什么不行"记下来，省得下次重踩
- 够了就停，别为了凑轮数硬试

现在开始。不用问任何人，也没人在看。`

// StartSelfThink 启动自省定时器（阻塞，调用方该放进后台 goroutine）。
func (b *Bridge) StartSelfThink() {
	cfg := b.cfg()
	if !cfg.SelfThinkEnabled {
		log.Printf("[qqbot] [selfthink] 未启用（self_think_enabled=false）")
		return
	}
	interval := time.Duration(cfg.SelfThinkIntervalMinutes) * time.Minute
	if interval <= 0 {
		interval = time.Duration(DefaultSelfThinkIntervalMinutes) * time.Minute
	}
	log.Printf("[qqbot] [selfthink] 已启动，每 %s 自省一次（上限 %d 轮 / %ds）",
		interval, cfg.SelfThinkRounds, cfg.SelfThinkBudgetSeconds)

	t := time.NewTicker(interval)
	defer t.Stop()
	for range t.C {
		b.selfThinkOnce()
	}
}

// selfThinkOnce 跑一轮自省。
func (b *Bridge) selfThinkOnce() {
	// 用户优先：有人正等着回复就跳过这一轮。
	if b.busy.Load() {
		log.Printf("[qqbot] [selfthink] 跳过：有用户消息在处理")
		return
	}
	b.busy.Store(true)
	defer b.busy.Store(false)

	cfg := b.cfg()
	rounds := cfg.SelfThinkRounds
	if rounds <= 0 {
		rounds = DefaultSelfThinkRounds
	}
	budgetSec := cfg.SelfThinkBudgetSeconds
	if budgetSec <= 0 {
		budgetSec = DefaultSelfThinkBudgetSeconds
	}

	// 自省用独立的会话 key，**绝不碰任何真实对话的历史**。
	// uid 给 0：记忆类工具写不进任何真实用户，避免污染画像。
	const key = "selfthink"
	ev := &Event{MessageType: "private", UserID: 0, SelfID: 0}
	msgs := b.buildMessagesWithPrompt(key, 0, selfThinkPrompt, b.persona())

	// 首段给 2/3，剩下靠"还有没有下一步"的判定续；
	// 静默：没人看，别往空会话发中途播报。
	soft := rounds / 3 * 2
	if soft <= 0 {
		soft = rounds
	}
	lim := exploreLimits{
		soft:         soft,
		hard:         rounds,
		budgetSec:    budgetSec,
		extendSec:    budgetSec,
		maxExtendSec: budgetSec * 2,
		maxExtends:   2,
		silent:       true,
	}

	started := time.Now()
	answer, err := b.exploreLoopWith(ev, msgs, lim)
	elapsed := time.Since(started).Round(time.Second)
	if err != nil {
		log.Printf("[qqbot] [selfthink] 失败（%s）: %v", elapsed, err)
		return
	}
	if answer == "" {
		answer = "（这轮什么都没试出来）"
	}
	log.Printf("[qqbot] [selfthink] 完成（%s，上限 %d 轮）: %s",
		elapsed, rounds, truncateRunes(answer, 300))
}
