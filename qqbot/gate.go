package qqbot

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// gate.go —— 激活/静默状态机。
//
// 为什么需要：群里"监听所有消息"会一直回话，吵且烧额度。这里加一层闸门：
//
//	idle   —— 只有出现**激活词**（或被 @）才应声，应声后进入 active
//	active —— 激活期（默认 5 分钟）内正常回话，每说一句自动续期
//	silent —— 被**中断词**打断后静默（默认 60 秒），期间**任何消息都不处理**
//	          （连激活词、指令也不认——这是刻意的：用户说"闭嘴"就是真闭嘴）
//
// 作用域按会话（群 or 私聊）而不是按人：群里一个人激活，大家都能接着聊；
// 一个人喊闭嘴，整个群安静 60 秒——这符合"群聊是一个房间"的直觉。

type gateMode int

const (
	modeIdle gateMode = iota
	modeActive
	modeSilent
)

func (m gateMode) String() string {
	switch m {
	case modeActive:
		return "active"
	case modeSilent:
		return "silent"
	default:
		return "idle"
	}
}

type gateState struct {
	mode  gateMode
	until time.Time
	// hits 统计该会话被激活次数（后台观测用）
	hits int
	// recent 最近几条消息（房间级），用于判断激活词是"在叫 bot"还是"顺口提到"。
	recent []string
}

// gateRecentMax 保留多少条最近消息做上下文判断（用户要求 10 条）。
const gateRecentMax = 10

// Gate 会话闸门。
type Gate struct {
	mu     sync.Mutex
	states map[string]*gateState
}

// NewGate 构造闸门。
func NewGate() *Gate { return &Gate{states: map[string]*gateState{}} }

// Decision 闸门判定结果。
type Decision struct {
	Allow  bool
	Mode   string // idle / active / silent
	Reason string // activated / in_window / interrupted / silent / idle / expired
	Until  time.Time
}

// SummonJudge 语义判定回调：给定房间最近消息和当前消息，判断是不是在叫 bot。
//
// 由上层注入（bridge 用一次轻量模型调用实现），gate 本身不碰网络。
// 返回 (true=在叫, false=不是)。调用**不持锁**，可以慢。
type SummonJudge func(recent []string, text string) bool

// Decide 判定这条消息是否该被处理，并推进状态机。
//
// key 是会话键（群/私聊），text 是抽好的纯文本，atBot 表示是否 @ 了机器人。
// judge 可传 nil（纯规则判定，测试/降级用）。
func (g *Gate) Decide(cfg Config, key, text string, atBot bool, judge SummonJudge) Decision {
	d, pend := g.decideRules(cfg, key, text, atBot)
	if pend == nil {
		return d
	}
	// 规则判不了 → 锁外问一轮模型，再回来落状态。
	// 绝不能持锁调模型：那会把整个房间的消息串行堵在网络上（一次调用 1~3 秒）。
	summoned := false
	if judge != nil {
		summoned = judge(pend.recent, text)
	}
	return g.applySummon(cfg, key, summoned, judge == nil)
}

// pendingSummon 规则说不清、需要模型裁决时的上下文快照。
type pendingSummon struct {
	recent []string
}

// decideRules 纯规则判定（持锁）。
// 需要一个模型裁决时返回 pending（调用方负责锁外判定后再调 applySummon）。
func (g *Gate) decideRules(cfg Config, key, text string, atBot bool) (Decision, *pendingSummon) {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	// 房间状态表只在 Reset 时删 → 换群/改名会留垃圾。
	// 超过阈值时清掉「窗口已过期」的状态（mode 回到 idle，等价于新房间）。
	if len(g.states) > 256 {
		now := time.Now()
		for k, st := range g.states {
			if !st.until.IsZero() && st.until.Before(now) {
				delete(g.states, k)
			}
		}
	}

	st := g.states[key]
	if st == nil {
		st = &gateState{}
		g.states[key] = st
	}
	// 记录最近消息（房间级上下文）：判断"是不是在叫 bot"要用到。
	if t := strings.TrimSpace(text); t != "" {
		st.recent = append(st.recent, t)
		if len(st.recent) > gateRecentMax {
			st.recent = st.recent[len(st.recent)-gateRecentMax:]
		}
	}

	hasKeyword := func(list []string) bool {
		if len(list) == 0 || strings.TrimSpace(text) == "" {
			return false
		}
		lower := strings.ToLower(text)
		for _, k := range list {
			k = strings.ToLower(strings.TrimSpace(k))
			if k != "" && strings.Contains(lower, k) {
				return true
			}
		}
		return false
	}

	// 0) 冷静指令最高优先：@机器人 + 冷静词 → 直接进冷静期（默认 5 分钟）。
	//    放在最前面是因为它要能把"激活期"和"已静默期"都升级加长——用户明确要求安静时，
	//    剩下的 60 秒静默不该覆盖"冷静 5 分钟"。
	if atBot && hasKeyword(cfg.CalmKeywords) {
		until := now.Add(time.Duration(cfg.CalmSeconds) * time.Second)
		if until.After(st.until) {
			st.until = until
		}
		st.mode = modeSilent
		return Decision{Allow: false, Mode: modeSilent.String(), Reason: "calm", Until: st.until}, nil
	}

	// 1) 静默期：什么都不处理，连激活词也不认（到期自动回 idle）
	if st.mode == modeSilent {
		if now.Before(st.until) {
			return Decision{Allow: false, Mode: modeSilent.String(), Reason: "silent", Until: st.until}, nil
		}
		st.mode = modeIdle
	}

	// 2) 激活期：中断词优先，其次续期后放行
	if st.mode == modeActive {
		if now.Before(st.until) {
			if hasKeyword(cfg.InterruptKeywords) {
				st.mode = modeSilent
				st.until = now.Add(time.Duration(cfg.SilenceSeconds) * time.Second)
				return Decision{Allow: false, Mode: modeSilent.String(), Reason: "interrupted", Until: st.until}, nil
			}
			// 说话即续期（滑动窗口）：聊得越热越不容易掉线
			st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
			return Decision{Allow: true, Mode: modeActive.String(), Reason: "in_window", Until: st.until}, nil
		}
		st.mode = modeIdle
	}

	// 3) 空闲：中断词也要能生效（用户可能想先叫停再说）
	if hasKeyword(cfg.InterruptKeywords) {
		st.mode = modeSilent
		st.until = now.Add(time.Duration(cfg.SilenceSeconds) * time.Second)
		return Decision{Allow: false, Mode: modeSilent.String(), Reason: "interrupted", Until: st.until}, nil
	}

	// 4) 空闲：被 @ 或命中激活词 → 决定是否激活
	//
	// 分两层：
	//   - **@ 机器人**：无条件放行（最明确的召唤，不需要再问模型）。
	//   - **命中激活词**：先过纯规则（明确召唤「在吗/出来」、明确提及「小八嘎的视频」、
	//     感叹词「我去」都有定论）；规则说不清的（极短称呼、模糊长句）**交给模型裁决一轮**。
	//     光靠词表判不准：「小八嘎呢」是叫它，「小八嘎挺能装」是在说它。
	if atBot {
		st.mode = modeActive
		st.hits++
		st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
		return Decision{Allow: true, Mode: modeActive.String(), Reason: "activated_at", Until: st.until}, nil
	}
	if hasKeyword(cfg.ActivationKeywords) {
		switch summonVerdictOf(st.recent, text, cfg.ActivationKeywords) {
		case summonYes:
			st.mode = modeActive
			st.hits++
			st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
			return Decision{Allow: true, Mode: modeActive.String(), Reason: "activated", Until: st.until}, nil
		case summonNo:
			return Decision{Allow: false, Mode: modeIdle.String(), Reason: "not_summon"}, nil
		default: // summonUnsure → 模型裁决（锁外调，见 Decide）
			return Decision{}, &pendingSummon{recent: append([]string(nil), st.recent...)}
		}
	}

	return Decision{Allow: false, Mode: modeIdle.String(), Reason: "idle"}, nil
}

// applySummon 把模型裁决落成状态推进（持锁）。
// rulesOnly=true 表示没有可用 judge（纯规则降级）→ 按「宁可漏激活别误激活」处理。
func (g *Gate) applySummon(cfg Config, key string, summoned, rulesOnly bool) Decision {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.states[key]
	if st == nil {
		return Decision{Allow: false, Mode: modeIdle.String(), Reason: "idle"}
	}
	if !summoned {
		reason := "not_related"
		if rulesOnly {
			reason = "not_related_rules"
		}
		return Decision{Allow: false, Mode: modeIdle.String(), Reason: reason}
	}
	st.mode = modeActive
	st.hits++
	st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
	return Decision{Allow: true, Mode: modeActive.String(), Reason: "activated_llm", Until: st.until}
}

// GateView 后台展示用的会话状态。
type GateView struct {
	Key   string `json:"key"`
	Mode  string `json:"mode"`
	Until string `json:"until,omitempty"`
	Hits  int    `json:"hits"`
}

// Snapshot 返回所有会话的闸门状态（按模式+到期时间排序）。
func (g *Gate) Snapshot() []GateView {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]GateView, 0, len(g.states))
	for k, st := range g.states {
		v := GateView{Key: k, Mode: st.mode.String(), Hits: st.hits}
		if st.mode != modeIdle && !st.until.IsZero() {
			v.Until = st.until.Format("15:04:05")
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Mode != out[j].Mode {
			return out[i].Mode < out[j].Mode
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Reset 清空某会话状态（后台手动解除静默用）。
func (g *Gate) Reset(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.states, key)
}

// interjectionKeywords 日常感叹类激活词：单独出现基本不是叫人。
// 配置里默认激活词含「我去」——不加这条会把"我去，这什么鬼"全当成召唤。
var interjectionKeywords = map[string]bool{
	"我去": true, "我靠": true, "哎哟": true, "卧槽": true, "我的天": true,
}

// summonVerdict 激活判定的三态结果。
type summonVerdict int

const (
	summonNo     summonVerdict = iota // 明确不是叫它
	summonYes                         // 明确在叫它
	summonUnsure                      // 规则判不了 → 交给模型裁决
)

// summonVerdictOf 用纯规则判断激活词是「在叫 bot」还是「顺口提到」。
//
// 只有三种能定论的情况给明确值，其余一律 unsure（交给模型）：
//  1. 明确提及 → no：「X的」「X真/好/太/很」「看了X」「听说X」
//  2. 明确召唤 → yes：「在吗」「出来」「叫」「帮」「查」「问」「呢」
//  3. 纯感叹词（「我去」）→ no
//
// 极短称呼（「小八嘎」）和模糊长句都属于**判不了**——词表判断不了语气，
// 这正是要模型走一轮的原因。
func summonVerdictOf(recent []string, text string, keywords []string) summonVerdict {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return summonNo
	}
	hit := ""
	for _, k := range keywords {
		k = strings.ToLower(strings.TrimSpace(k))
		if k != "" && strings.Contains(lower, k) {
			hit = k
			break
		}
	}
	if hit == "" {
		return summonNo
	}

	// 1) 明确提及（在聊 bot 本身，不是叫它）
	for _, suffix := range []string{"的", "真", "好", "太", "很", "挺", "最"} {
		if strings.Contains(lower, hit+suffix) {
			return summonNo
		}
	}
	for _, prefix := range []string{"看了", "听说", "关注", "提到", "上次"} {
		if strings.Contains(lower, prefix+hit) {
			return summonNo
		}
	}

	// 2) 明确召唤
	for _, s := range []string{"在吗", "在不在", "出来", "滚出来", "叫", "帮", "查", "问", "呢", "来一下"} {
		if strings.Contains(lower, s) {
			return summonYes
		}
	}

	// 3) 感叹类激活词（"我去"这种日常感叹）：默认不算召唤。
	//    注意不能按"消息长度"判——那会误伤「小八嘎」这种真称呼。
	//    真要用它叫人时通常带"帮我/查/问"（已在规则 2 返回 yes）。
	if interjectionKeywords[hit] {
		return summonNo
	}

	// 其余：极短称呼 / 模糊长句 → 规则判不了，交给模型。
	return summonUnsure
}
