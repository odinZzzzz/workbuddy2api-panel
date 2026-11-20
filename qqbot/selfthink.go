// selfthink.go —— 定时自省：没人找它的时候，自己找件有价值的事研究到底。
//
// 为什么要有这个：用户要的是「散养在手机里」。只被动应答的话，它的知识库
// 永远停在"别人问过的那点东西"上——没人问就永远不学。每小时给一段独处时间，
// 自己翻群聊、翻知识库、查资料、试命令、存卡片，这才是活物该有的样子。
//
// P1/P2 改动：不再自己直接跑 exploreLoop（那会绕过队列、和用户并发打网关）。
// 现在只负责「到点投一个低优先 Signal」，由独立自省 worker 执行，与用户 worker 并行、互不阻塞；
// 不需要 busy 让路：
//   - 有 open agenda → 续做它，而不是每次从「自己找件事」重新开始
//   - silent：不往任何会话发消息，产物只有 KB 卡 / agenda / trace
//
// 三条边界（都不是限制它思考，是防止它把自己玩成噪音源）：
//  1. **用户不受阻塞**：自省 worker 与用户 worker 各自一条 goroutine
//  2. **不发声**：silent 模式，没有中途播报、不往任何会话发消息
//  3. **有硬顶**：轮数和时间都有上限，跑不完写 agenda 断点，下一小时接着做
package qqbot

import (
	"log"
	"time"
)

const selfThinkPrompt = `现在没人找你，你有空。这是自主探索时间，不是例行巡检，也不必交作业。

先发散，再收束：提出三个不同领域的候选问题：一个实用问题、一个纯粹好奇的问题、一个创造性的小作品。选择其中有新信息可拿、能做小实验、成本适中的一个。选题由你决定，没值得做的事也可以正常空闲。

方向不限于游戏：科学、历史、语言、艺术、音乐、数学、编程、游戏设计、生活技巧、反直觉现象、相反观点、已有工具的新组合都可以。这些只是灵感，不是固定清单。不要因为枪型清单或系统状态好查，就每小时重复它们。

开始时明确：问题是什么、当前猜想是什么、什么结果支持或推翻它。用 run_shell / web_search 等工具真的查、试、比较；查询结果是研究输入，不是完成证明。遇到反例修正判断，区分来源事实、作者观点和自己的猜想。

先读已有方法和断点。续做已有任务时沿原目标推进，没有新条件不要重复相同查询；连续几次在一个主题打转就跨一个领域。历史工具仅能看到它实际作用域内的记录，不要假装读到了群聊。

有明确新实验就继续，没新信息、已回答或代价过高就停。150轮是上限，不是最低消费。没结论也记录试过什么、排除什么、下次什么条件变化后值得再试。

有可复用结论就 remember_solution 存卡：问题、步骤、真实验证结果、适用环境、限制、来源和未确认项。保存后验证能检索，猜想别当事实，不为证明成长制造卡片。改名字或语气是自我表达，不等于能力提升。

这是内部研究，步骤和证据可以完整记录，不受外发闲聊短句风格限制。结束摘要：这次好奇／实际做了／新发现或失败原因／留下了什么／下一步。没有产物明确说没有。

默认不联系别人、不发群消息、不修改无关服务、不批量删除文件；PC任务使用独立探索目录，避免碰正在使用的项目。现在从真正让你好奇的问题开始。`

// StartSelfThink 启动自省定时器（阻塞，调用方该放进后台 goroutine）。
// 它只投递 Signal，不直接跑模型——执行权归 agentLoop。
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
	// 第 4 个时钟：议程到期检查（每 5 分钟看一眼 due 到了没）。
	// 和整点自省分开，这样「卡住的活」不用等满一小时才续做。
	dueTicker := time.NewTicker(5 * time.Minute)
	defer dueTicker.Stop()
	for {
		select {
		case <-t.C:
			b.selfThinkOnce()
		case <-dueTicker.C:
			b.enqueueDueAgenda()
		}
	}
}

// enqueueDueAgenda 把到期的 open 议程投成低优先 Signal。
func (b *Bridge) enqueueDueAgenda() {
	it, ok := b.agenda.NextOpen()
	if !ok || it.Due == "" {
		return
	}
	due, err := time.Parse(time.RFC3339, it.Due)
	if err != nil || time.Now().Before(due) {
		return
	}
	const key = "selfthink"
	ev := &Event{MessageType: "private", UserID: 0, SelfID: 0}
	msgs := b.buildMessagesWithPrompt(key, 0, it.Prompt(), b.persona())
	log.Printf("[qqbot] [agenda] 到期续做 %s: %s", it.ID, truncateRunes(it.Goal, 60))
	b.enqueueLow(loopSignal{
		kind: loopAgenda, ev: ev, key: key, silent: true, startedAt: time.Now(),
		msgs: msgs, agendaID: it.ID, agendaGoal: it.Goal,
	})
}

// selfThinkOnce 组装一个自省 Signal 投进低优先队列。
// 有 open agenda 就把它压成续做指令塞进 msgs（P1 连续性）。
func (b *Bridge) selfThinkOnce() {
	const key = "selfthink"
	ev := &Event{MessageType: "private", UserID: 0, SelfID: 0}

	var msgs []chatMsg
	agendaID, goal := "", ""
	if it, ok := b.agenda.NextOpen(); ok {
		agendaID, goal = it.ID, it.Goal
		msgs = b.buildMessagesWithPrompt(key, 0, it.Prompt(), b.persona())
		log.Printf("[qqbot] [selfthink] 续做 agenda %s: %s", it.ID, truncateRunes(it.Goal, 60))
	} else {
		msgs = b.buildMessagesWithPrompt(key, 0, selfThinkPrompt, b.persona())
	}

	b.enqueueLow(loopSignal{
		kind: loopSelfThink, ev: ev, key: key, silent: true, startedAt: time.Now(),
		msgs: msgs, agendaID: agendaID, agendaGoal: goal,
	})
}
