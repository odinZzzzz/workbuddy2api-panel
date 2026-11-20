package qqbot

import (
	"math/rand"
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
	// recent 最近几条消息（房间级，带时间戳）：既用于判断"该不该插话"，
	// 也用于发送前二次分析（生成期间是否又来了新消息）。
	recent []recentEntry

	// 主动插话节流（房间级）：@ 和明确召唤不受限，只约束"自己判断可以插"的情况。
	lastProactive  time.Time
	proactiveHour  int64
	proactiveCount int
}

// gateRecentMax 保留多少条最近消息做上下文判断（用户要求 10 条）。
const gateRecentMax = 10

// recentEntry 房间最近的一条消息（文本 + 到达时间）。
type recentEntry struct {
	text string
	at   time.Time
}

// texts 取出纯文本（供判定函数使用）。
func recentTexts(entries []recentEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.text)
	}
	return out
}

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

// ChimeJudge 语义判定回调：给定房间最近消息和当前消息，判断**这句话该不该插**。
//
// 判定的不是「有没有叫我」，而是「我能不能接这句话」——群里聊改枪码、议论它，
// 都不是在叫它，但插一句是自然的；两个人聊私事就不该凑热闹。
//
// 由上层注入（bridge 用一次轻量模型调用实现），gate 本身不碰网络。
// 调用**不持锁**，可以慢（1~3 秒）。
type ChimeJudge func(recent []string, text string) bool

// Decide 判定这条消息是否该被处理，并推进状态机。
//
// key 是会话键（群/私聊），text 是抽好的纯文本，atBot 表示是否 @ 了机器人。
// judge 可传 nil（纯规则判定，测试/降级用）。
func (g *Gate) Decide(cfg Config, key, text string, atBot bool, judge ChimeJudge) Decision {
	d, pend := g.decideRules(cfg, key, text, atBot)
	if pend == nil {
		return d
	}
	if pend.proactive && cfg.ProactiveReplyPercent > 0 {
		return g.applyChime(cfg, key, proactiveRoll(cfg.ProactiveReplyPercent, rand.Intn(100)), false, true)
	}
	// 规则判不了 → 锁外问一轮模型，再回来落状态。
	//
	// **绝不能持锁调模型**：一次 1~3 秒，会把整个房间的消息串行堵在网络后面。
	// judge 为 nil 表示纯规则降级（测试/关闭开关）→ 按"不插"处理。
	if judge == nil {
		return g.applyChime(cfg, key, false, true, pend.proactive)
	}
	chime := judge(pend.recent, text)
	return g.applyChime(cfg, key, chime, false, pend.proactive)
}

func proactiveRoll(percent, roll int) bool {
	if percent > 100 {
		percent = 100
	}
	return percent > 0 && roll >= 0 && roll < percent
}

// pendingChime 规则说不清、需要模型裁决时的上下文快照。
type pendingChime struct {
	recent    []string
	proactive bool // true = 主动插话（受节流约束），false = 被叫/召唤
}

// decideRules 纯规则判定（持锁）。
// 需要一个模型裁决时返回 pending（调用方负责锁外判定后再调 applyChime）。
func (g *Gate) decideRules(cfg Config, key, text string, atBot bool) (Decision, *pendingChime) {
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
		st.recent = append(st.recent, recentEntry{text: t, at: now})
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

	// 4) 空闲：@ 机器人 → 无条件激活（最明确的召唤，不浪费模型）
	if atBot {
		st.mode = modeActive
		st.hits++
		st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
		return Decision{Allow: true, Mode: modeActive.String(), Reason: "activated_at", Until: st.until}, nil
	}

	// 5) 明确召唤词（在吗/出来/帮/查/问/呢）→ 规则直接定论，不花模型
	if hasKeyword(cfg.ActivationKeywords) &&
		summonVerdictOf(recentTexts(st.recent), text, cfg.ActivationKeywords) == summonYes {
		st.mode = modeActive
		st.hits++
		st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
		return Decision{Allow: true, Mode: modeActive.String(), Reason: "activated", Until: st.until}, nil
	}

	// 6) **其余所有消息**都交给模型判断"能不能插话"（不再强制唤醒词）。
	//
	// 用户要求：所有消息都读取，自己判断该不该说话。
	// 代价是每条消息一次轻量调用，所以必须节流——否则群里一天上百条消息会把它变成刷屏机。
	// 节流只约束这条"主动插话"路径：@ 和明确召唤（上面两条）不受限。
	if !cfg.NoProactive {
		if !allowProactive(cfg, st, now) {
			return Decision{Allow: false, Mode: modeIdle.String(), Reason: "proactive_throttled"}, nil
		}
		return Decision{}, &pendingChime{recent: recentTexts(st.recent), proactive: true}
	}

	return Decision{Allow: false, Mode: modeIdle.String(), Reason: "idle"}, nil
}

// allowProactive 主动插话节流（房间级）：冷却 + 每小时上限。
//
// 为什么必须节流：取消唤醒词强制后，每条群消息都会进判定。如果判定说"能插"就回，
// 群里一天上百条消息会把 bot 变成刷屏机。规则：
//   - 上次主动插话后 ProactiveCooldownSeconds 内不再主动插
//   - 每个自然小时最多 ProactivePerHour 次
//
// 被 @ / 明确召唤不受这两条限制（那是别人点它，必须应）。
func allowProactive(cfg Config, st *gateState, now time.Time) bool {
	if cool := time.Duration(cfg.ProactiveCooldownSeconds) * time.Second; cool > 0 &&
		!st.lastProactive.IsZero() && now.Sub(st.lastProactive) < cool {
		return false
	}
	hour := now.Unix() / 3600
	if st.proactiveHour != hour {
		st.proactiveHour = hour
		st.proactiveCount = 0
	}
	return cfg.ProactivePerHour <= 0 || st.proactiveCount < cfg.ProactivePerHour
}

// applyChime 把模型裁决落成状态推进（持锁）。
// rulesOnly=true 表示没有可用 judge（纯规则降级）→ 按「宁可少说别乱说」处理。
func (g *Gate) applyChime(cfg Config, key string, chime, rulesOnly, proactive bool) Decision {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.states[key]
	if st == nil {
		return Decision{Allow: false, Mode: modeIdle.String(), Reason: "idle"}
	}
	if !chime {
		reason := "no_chime"
		if rulesOnly {
			reason = "no_chime_rules"
		}
		return Decision{Allow: false, Mode: modeIdle.String(), Reason: reason}
	}
	st.hits++
	if proactive {
		// 主动插话：**只放行这一条，不开激活窗口**。
		//
		// 为什么：开了 active 之后，后续所有消息都走 in_window 分支无条件放行，
		// 冷却与小时上限全部失效（单测实测过）。「插一句」和「被叫了陪着聊」
		// 是两件事——后者才该开窗口。
		st.lastProactive = now
		hour := now.Unix() / 3600
		if st.proactiveHour != hour {
			st.proactiveHour = hour
			st.proactiveCount = 0
		}
		st.proactiveCount++
		return Decision{Allow: true, Mode: modeIdle.String(), Reason: "chime_in"}
	}
	// 被叫/召唤：开启激活窗口（接下来几分钟可以自然参与）
	st.mode = modeActive
	st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
	return Decision{Allow: true, Mode: modeActive.String(), Reason: "chime_in", Until: st.until}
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

// MessagesSince 返回某房间在 after 之后到达的消息（不含更早的）。
//
// 用途：发送前二次分析——回复生成要几秒到十几秒，这期间群里可能又有人说话
// （抢答、改口、换话题），此时那条回复可能已经不合时宜。
func (g *Gate) MessagesSince(key string, after time.Time) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.states[key]
	if st == nil {
		return nil
	}
	var out []string
	for _, e := range st.recent {
		if e.at.After(after) {
			out = append(out, e.text)
		}
	}
	return out
}
