// loop.go —— AgentLoop：用户消息与自省各用独立 worker。
//
// 用户 Signal 走 loopQ，自省/议程走 loQ；两条队列各有一个常驻 goroutine，
// 用户 worker 与自省 worker 两个独立 goroutine，互不阻塞，自省长跑不会占用
// 用户回复的消费者。队列仍保持有界：用户消息不丢，低优先任务满了丢弃。
//
// 见 LOOP_DESIGN.md §7。回滚只需把 handleEvent 里 enqueue 换回 safeGo("reply")。
package qqbot

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/qqbot/internal/safego"
)

// loopKind 区分 Signal 来源，决定优先级与是否发送。
type loopKind uint8

const (
	loopUser      loopKind = iota // POST /onebot，最高优先，要 send
	loopSelfThink                 // 整点自省，silent
	loopAgenda                    // 议程到期，silent
)

// loopSignal 一次 Step 的输入。reply 路径所需参数原样带上，避免再拆 Event。
type loopSignal struct {
	kind       loopKind
	ev         *Event
	key        string
	name       string
	text       string
	historyRaw string
	atTargets  []int64
	prompt     string
	images     []string
	silent     bool
	startedAt  time.Time
	// 自省/议程轮专用：预算消息、续做的议程 id 与目标。用户轮全为空。
	msgs       []chatMsg
	agendaID   string
	agendaGoal string
}

// replySignal 把 handleEvent 的参数打包（唯一构造入口，避免字段漏填）。
func replySignal(ev *Event, key, name, text, historyRaw string, atTargets []int64, prompt string, images []string) loopSignal {
	return loopSignal{
		kind: loopUser, ev: ev, key: key, name: name, text: text, historyRaw: historyRaw,
		atTargets: atTargets, prompt: prompt, images: images, startedAt: time.Now(),
	}
}

// StartLoop 启动两个独立 worker（阻塞，供 safego.Go 调用）。
// 两条队列都有界：用户队列满时阻塞等待；低优先队列满时由 enqueueLow 丢弃。
func (b *Bridge) StartLoop() {
	hi := make(chan loopSignal, 64)
	lo := make(chan loopSignal, 16)
	b.mu.Lock()
	if b.loopQ != nil {
		b.mu.Unlock()
		return // 幂等，别起两套 worker
	}
	b.loopQ = hi
	b.loQ = lo
	b.mu.Unlock()
	b.startScoreLoop()

	var wg sync.WaitGroup
	wg.Add(2)
	safego.Go("agentloop user", func() {
		defer wg.Done()
		for s := range hi {
			b.runSignal(s)
		}
	})
	safego.Go("agentloop reflective", func() {
		defer wg.Done()
		for s := range lo {
			b.runSignal(s)
		}
	})
	wg.Wait()
}

// enqueueUser 用户消息：高优先，队列满也等（绝不丢用户的话）。
func (b *Bridge) enqueueUser(s loopSignal) {
	b.mu.Lock()
	q := b.loopQ
	b.mu.Unlock()
	if q == nil { // loop 没启动（测试/降级）：回退到旧路径
		safego.Go("reply fallback", func() { b.reply(s.ev, s.key, s.name, s.text, s.historyRaw, s.atTargets, s.prompt, s.images) })
		return
	}
	q <- s
}

// enqueueLow 自省/议程：低优先，满了就丢（下个周期还会来）。
func (b *Bridge) enqueueLow(s loopSignal) {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.loQ
	if q == nil || b.reflectPending {
		return
	}
	b.reflectPending = true
	select {
	case q <- s:
	default:
		b.reflectPending = false
		log.Printf("[qqbot] [loop] 低优先队列满，丢弃 kind=%d（下个周期再来）", s.kind)
	}
}

// runSignal 跑一次 Step：reply 已经包含 Deliver（send）+ history 写入，
// 这里在它之后补 Reflect（trace / agenda / 完成标记）。
func (b *Bridge) runSignal(s loopSignal) {
	if s.silent {
		defer func() { b.mu.Lock(); b.reflectPending = false; b.mu.Unlock() }()
		b.runReflective(s)
		return
	}
	b.reply(s.ev, s.key, s.name, s.text, s.historyRaw, s.atTargets, s.prompt, s.images)
	// Reflect：用户轮成功走完，留一条痕迹（成功也写，§6「没有白跑一轮」）。
	b.trace.Write(TraceSelfDone, s.key, s.ev.UserID, "user_round", "", nil)
}

// runReflective 自省/议程轮：不 send，只跑 exploreLoop 并落 ΔState。
func (b *Bridge) runReflective(s loopSignal) {
	cfg := b.cfg()
	rounds := cfg.SelfThinkRounds
	if rounds <= 0 {
		rounds = DefaultSelfThinkRounds
	}
	budgetSec := cfg.SelfThinkBudgetSeconds
	if budgetSec <= 0 {
		budgetSec = DefaultSelfThinkBudgetSeconds
	}
	soft := rounds / 3 * 2
	if soft <= 0 {
		soft = rounds
	}
	var actualMsgs []chatMsg
	lim := exploreLimits{
		soft: soft, hard: rounds, budgetSec: budgetSec,
		extendSec: budgetSec, maxExtendSec: budgetSec * 2, maxExtends: 2, silent: true,
		capture: func(msgs []chatMsg) { actualMsgs = msgs },
	}
	started := time.Now()
	answer, err := b.exploreLoopWith(s.ev, s.msgsForReflect(), lim)
	elapsed := time.Since(started).Round(time.Second)
	tried := toolSnippets(actualMsgs, 4)
	if err != nil || reflectiveIncomplete(answer) {
		why := "empty_or_fallback"
		if err != nil {
			why = "error: " + err.Error()
		}
		log.Printf("[qqbot] [selfthink] 待续（%s）: %s", elapsed, why)
		b.trace.Write(TraceEmpty, "selfthink", 0, why, answer, tried)
		b.agenda.Defer(s.agendaID, s.goalForReflect(), why,
			"检查最近工具结果，换一个有新信息的实验；完成后存卡并验证可检索", tried)
		return
	}
	if b.reflectiveSavedSolution(actualMsgs) {
		b.trace.Write(TraceSelfDone, "selfthink", 0, "solution_saved_and_retrievable", answer, tried)
		if s.agendaID != "" {
			b.agenda.Done(s.agendaID)
		}
		return
	}
	// 成文只表示本轮结束，不把自然语言自评当成验证通过。
	b.trace.Write(TraceSelfDone, "selfthink", 0, "round_finished_unverified", answer, tried)
	log.Printf("[qqbot] [selfthink] 本轮结束（%s，上限 %d 轮，待验证）: %s", elapsed, rounds, truncateRunes(answer, 300))
	if s.agendaID != "" {
		b.agenda.Defer(s.agendaID, s.goalForReflect(), "结论待验证", "验证产物可用、可检索后再完成议程", tried)
	}
}

// 成功保存的工具回执还需在配置知识库中实际检索回来；仅证明持久化闭环，
// 不宣称方法本身经过独立语义验证。
func (b *Bridge) reflectiveSavedSolution(msgs []chatMsg) bool {
	type savedSolution struct {
		Name string `json:"name"`
		Body string `json:"body"`
	}
	pending := map[string]savedSolution{}
	for _, m := range msgs {
		if m.Role == "assistant" {
			for _, call := range m.ToolCalls {
				if call.Function.Name != "remember_solution" {
					continue
				}
				var in savedSolution
				if json.Unmarshal([]byte(call.Function.Arguments), &in) == nil {
					pending[call.ID] = in
				}
			}
		}
		if m.Role != "tool" || !strings.HasPrefix(m.Content, "已存进知识库：") {
			continue
		}
		saved := pending[m.ToolCallID]
		if strings.TrimSpace(saved.Name) == "" || strings.TrimSpace(saved.Body) == "" {
			continue
		}
		entries := loadKBDir(b.cfg().KBDir)
		for _, hit := range matchKBIn(entries, cleanSolutionLine(saved.Name), len(entries)) {
			if strings.Contains(hit.Text, strings.TrimSpace(saved.Body)) {
				return true
			}
		}
	}
	return false
}

func reflectiveIncomplete(answer string) bool {
	clean := strings.TrimSpace(stripTextToolCalls(answer))
	if len([]rune(clean)) < 8 {
		return true
	}
	for _, prefix := range []string{"试到一半没词了", "试了几个办法都没通", fallbackReplyText} {
		if strings.HasPrefix(clean, prefix) {
			return true
		}
	}
	return false
}

// msgsForReflect 构造自省/议程轮的消息。有 agenda 就续做，否则用默认自省 prompt。
func (s loopSignal) msgsForReflect() []chatMsg {
	return s.msgs
}

func (s loopSignal) goalForReflect() string {
	if s.agendaGoal != "" {
		return s.agendaGoal
	}
	return "自省：找一件值得弄清楚的事并研究到底"
}

// isEvolveTool：执行完这类工具必须立刻刷新工具表（P2 契约）。
// plugin_list 只是读，不算；deepseek_code 内部会 POST /write，算。
func isEvolveTool(name string) bool {
	switch name {
	case "plugin_write", "plugin_delete", "plugin_reload", "deepseek_code", "restart_self":
		return true
	}
	return false
}
