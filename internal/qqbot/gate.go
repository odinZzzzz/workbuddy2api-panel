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

// Decide 判定这条消息是否该被处理，并推进状态机。
//
// key 是会话键（群/私聊），text 是抽好的纯文本，atBot 表示是否 @ 了机器人。
func (g *Gate) Decide(cfg Config, key, text string, atBot bool) Decision {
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
		return Decision{Allow: false, Mode: modeSilent.String(), Reason: "calm", Until: st.until}
	}

	// 1) 静默期：什么都不处理，连激活词也不认（到期自动回 idle）
	if st.mode == modeSilent {
		if now.Before(st.until) {
			return Decision{Allow: false, Mode: modeSilent.String(), Reason: "silent", Until: st.until}
		}
		st.mode = modeIdle
	}

	// 2) 激活期：中断词优先，其次续期后放行
	if st.mode == modeActive {
		if now.Before(st.until) {
			if hasKeyword(cfg.InterruptKeywords) {
				st.mode = modeSilent
				st.until = now.Add(time.Duration(cfg.SilenceSeconds) * time.Second)
				return Decision{Allow: false, Mode: modeSilent.String(), Reason: "interrupted", Until: st.until}
			}
			// 说话即续期（滑动窗口）：聊得越热越不容易掉线
			st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
			return Decision{Allow: true, Mode: modeActive.String(), Reason: "in_window", Until: st.until}
		}
		st.mode = modeIdle
	}

	// 3) 空闲：中断词也要能生效（用户可能想先叫停再说）
	if hasKeyword(cfg.InterruptKeywords) {
		st.mode = modeSilent
		st.until = now.Add(time.Duration(cfg.SilenceSeconds) * time.Second)
		return Decision{Allow: false, Mode: modeSilent.String(), Reason: "interrupted", Until: st.until}
	}

	// 4) 空闲：被 @ 或命中激活词（且语义上是在叫它）→ 激活
	//
	// 为什么要看语义：激活词表里有「我去」这种日常感叹词，光靠关键词会把
	// "我去，这什么鬼" 也当成召唤；反过来 "小八嘎的视频真好看" 也不是在叫它。
	// 判断用最近几条消息 + 当前句式的组合，见 looksLikeSummon。
	summon := atBot
	if !summon && hasKeyword(cfg.ActivationKeywords) {
		summon = looksLikeSummon(st.recent, text, cfg.ActivationKeywords)
	}
	if summon {
		st.mode = modeActive
		st.hits++
		st.until = now.Add(time.Duration(cfg.ActivationWindowSeconds) * time.Second)
		return Decision{Allow: true, Mode: modeActive.String(), Reason: "activated", Until: st.until}
	}

	return Decision{Allow: false, Mode: modeIdle.String(), Reason: "idle"}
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

// looksLikeSummon 判断消息里的激活词是「在叫 bot」还是「顺口提到」。
//
// 规则（从明确到模糊）：
//  1. 明确提及 → 不算：「X的」「X真/好/太/很」「看了X」「听说X」
//  2. 明确召唤 → 算：「在吗」「出来」「叫」「帮」「查」「问」「呢」
//  3. 纯感叹词（如「我去」）单独出现 → 不算
//  4. 极短消息（≤6 字，基本只有称呼）→ 算
//  5. 模糊长句 → 看最近几条：前文在聊 bot 就算，否则不算（宁可漏激活也别误激活）
func looksLikeSummon(recent []string, text string, keywords []string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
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
		return false
	}

	// 1) 明确提及（在聊 bot 本身，不是叫它）
	for _, suffix := range []string{"的", "真", "好", "太", "很", "挺", "最"} {
		if strings.Contains(lower, hit+suffix) {
			return false
		}
	}
	for _, prefix := range []string{"看了", "听说", "关注", "提到", "上次"} {
		if strings.Contains(lower, prefix+hit) {
			return false
		}
	}

	// 2) 明确召唤
	for _, s := range []string{"在吗", "在不在", "出来", "滚出来", "叫", "帮", "查", "问", "呢", "来一下"} {
		if strings.Contains(lower, s) {
			return true
		}
	}

	// 3) 感叹类激活词（"我去"这种日常感叹）：默认不算召唤。
	//    注意不能按"消息长度"判——那会误伤「小八嘎」这种真称呼。
	//    真要用它叫人时通常带"帮我/查/问"（已在规则 2 返回 true）。
	if interjectionKeywords[hit] {
		return false
	}

	// 4) 极短消息 ≈ 只有称呼
	if len([]rune(lower)) <= 6 {
		return true
	}

	// 5) 模糊：前文在聊 bot 才算
	for _, r := range recent {
		rl := strings.ToLower(r)
		for _, k := range keywords {
			if strings.Contains(rl, strings.ToLower(strings.TrimSpace(k))) {
				return true
			}
		}
	}
	return false
}
