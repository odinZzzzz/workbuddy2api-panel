package qqbot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// memory.go —— 按 QQ 号持久化的「人设记忆」。
//
// 为什么需要：群聊里所有人共享一份上下文时，龙王记不住"谁"说过什么——A 的梗会
// 串到 B 身上，人设也没法对同一个人保持连贯（上次骂过他，这次却像初次见面）。
// 这里给每个 QQ 号存一份轻量记忆：昵称、见他的次数、最近几句原话。
//
// 设计取舍：
//   - 只存"最近 N 句原话"而不做摘要：摘要要额外调模型（花钱、变慢），而群聊里
//     "他上次说了啥"用原话最省也最像人。
//   - 落盘用 JSON + 定期合并写（跟 tokenstore 同思路），崩溃最多丢几秒的观察。
//   - 记忆是**只增不减的观察**，不做"遗忘"策略：量级很小（每用户几行文本）。

// UserMemory 单个 QQ 号的记忆。
type UserMemory struct {
	UID       int64     `json:"uid"`
	Nick      string    `json:"nick,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	Count     int       `json:"count"`
	Notes     []string  `json:"notes,omitempty"`
	// Verdict 兼容旧数据的点评字段；已不再生成、不参与 Describe 输出。
	Verdict string `json:"verdict,omitempty"`
	// Affinity 好感度 -100~100：低=更刻薄，高=勉强认可。由确定性规则增减（不调模型）。
	Affinity int `json:"affinity,omitempty"`

	// NoteTimes 与 Notes 一一对应：第 i 句原话是什么时候说的。
	// 有了它模型才知道"他昨天说过 X"，而不是把旧话当成刚说的。
	NoteTimes []time.Time `json:"note_times,omitempty"`
	// HourHist 各小时（0-23）的发言次数，用来推断作息（夜猫子/早起型）。
	HourHist [24]int32 `json:"hour_hist,omitempty"`
	// TopicHits 话题关键词的累计命中次数（长期统计，不受 Notes 环形缓冲裁剪影响）。
	// 为什么单独存：Notes 只留最近几句，靠它统计"这人常聊什么"会被新消息冲掉——
	// 实测造了 2 条"改枪"再灌 50 条闲聊，话题就丢了。所以命中即累加，永不回退。
	TopicHits map[string]int `json:"topic_hits,omitempty"`
	// Traits 从对话里归纳出的特征标签（如「夜猫子」「爱问配置」），由 remember_note 写入。
	Traits []string `json:"traits,omitempty"`

	// 以下来自 OneBot get_stranger_info 的静态画像（一天拉一次，见 profile.go）
	QQLevel   int       `json:"qq_level,omitempty"`
	Sign      string    `json:"sign,omitempty"`
	Sex       string    `json:"sex,omitempty"`
	Age       int       `json:"age,omitempty"`
	City      string    `json:"city,omitempty"`
	Digits    int       `json:"digits,omitempty"`
	Avatar    string    `json:"avatar,omitempty"`
	ProfileAt time.Time `json:"profile_at,omitempty"`
}

// 存储与注入的两档上限（刻意分开）：
//   - notesStoreMax 落盘保留多少句（m.notes == 0 时生效，防 users.json 无限增长）
//   - notesForPrompt Describe 每轮注入多少句（system 每轮都进，必须小）
const (
	notesStoreMax  = 500
	notesForPrompt = 5
)

// Memory 记忆库。
type Memory struct {
	mu    sync.Mutex
	path  string
	notes int // 每用户保留几句
	users map[int64]*UserMemory
	dirty bool
}

// OpenMemory 打开（或新建）记忆库。path 为空 = 纯内存（测试用）。
func OpenMemory(path string, notesPerUser int) (*Memory, error) {
	// notesPerUser == 0 → 保留全部（内部另有 notesStoreMax 硬上限兜底）；
	// 负数按 0 处理。此前这里把 0 回落成 5，导致"默认保留全部"的配置永远不生效。
	if notesPerUser < 0 {
		notesPerUser = 0
	}
	m := &Memory{path: path, notes: notesPerUser, users: map[int64]*UserMemory{}}
	if path == "" {
		return m, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("qqbot memory: 创建目录: %w", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return m, nil
	}
	var file struct {
		Users []*UserMemory `json:"users"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("qqbot memory: 解析 %s: %w", path, err)
	}
	for _, u := range file.Users {
		if u == nil || u.UID == 0 {
			continue
		}
		m.users[u.UID] = u
	}
	return m, nil
}

// Observe 记录一次发言（昵称会被最新值覆盖）。
func (m *Memory) Observe(uid int64, nick, text string) {
	if uid == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	u := m.users[uid]
	if u == nil {
		u = &UserMemory{UID: uid, FirstSeen: now}
		m.users[uid] = u
	}
	if nick != "" {
		u.Nick = nick
	}
	u.LastSeen = now
	u.Count++
	// 作息直方图：只统计"几点说话"，用来给模型一个"这人什么时段出没"的印象
	if now.Hour() >= 0 && now.Hour() < 24 {
		u.HourHist[now.Hour()]++
	}
	// 话题命中累计（长期口径，与 Notes 的短期缓冲互补）
	if t := strings.TrimSpace(text); t != "" {
		for _, h := range topicHints {
			if strings.Contains(t, h.kw) {
				if u.TopicHits == nil {
					u.TopicHits = make(map[string]int, len(topicHints))
				}
				u.TopicHits[h.kw]++
			}
		}
	}
	if t := strings.TrimSpace(text); t != "" {
		// 单条截断：记忆是给人设用的提示，不是聊天归档
		if r := []rune(t); len(r) > 60 {
			t = string(r[:60]) + "…"
		}
		u.Notes = append(u.Notes, t)
		u.NoteTimes = append(u.NoteTimes, now)
		// 存储上限：m.notes == 0 表示"保留全部"，但仍设硬上限防止长期运行把
		// users.json 撑到几 MB（每句 ≤60 字，500 句约 30KB/人）。
		// 注意这与「注入上限」是两件事：Describe 另有 notesForPrompt 限制。
		limit := m.notes
		if limit <= 0 || limit > notesStoreMax {
			limit = notesStoreMax
		}
		if len(u.Notes) > limit {
			u.Notes = u.Notes[len(u.Notes)-limit:]
			// 时间戳跟着一起裁，保持一一对应
			if len(u.NoteTimes) > limit {
				u.NoteTimes = u.NoteTimes[len(u.NoteTimes)-limit:]
			}
		}
	}
	m.dirty = true
}

// Describe 生成给 prompt 用的记忆片段（无记忆返回空串）。
func (m *Memory) Describe(uid int64) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[uid]
	// 只有特点标签、还没说过话的人也算"有记忆"（否则 AddTrait 写了却不显示）
	if u == nil || (u.Count == 0 && len(u.Notes) == 0 && len(u.Traits) == 0) {
		return ""
	}
	// 压成一行：这段每轮都进 system，写得越长越贵，也越容易把语气带跑。
	// 只保留「是谁 / 多熟 / 印象」三件事，其余交给模型自己发挥。
	var b strings.Builder
	name := u.Nick
	if name == "" {
		name = "（无名）"
	}
	now := time.Now()
	fmt.Fprintf(&b, "【记忆】%s，第 %d 次说话", name, u.Count)
	if u.Affinity > 0 {
		fmt.Fprintf(&b, "，好感 %d/100（%s）", u.Affinity, AffinityTier(u.Affinity))
	}
	// 时间线：上次什么时候来的 + 作息特征（模型据此判断"是不是好久没见"）
	if !u.LastSeen.IsZero() {
		fmt.Fprintf(&b, "。上次说话 %s（%s）", relTime(u.LastSeen, now), clockLabel(u.LastSeen))
	}
	if pat := u.ActivePattern(); pat != "" {
		fmt.Fprintf(&b, "，%s", pat)
	}
	// 特点 = 自动归纳（话量/话题）+ 模型手记，去重后输出
	if traits := mergeTraits(u.deriveTraits(), u.Traits); len(traits) > 0 {
		fmt.Fprintf(&b, "。特点：%s", strings.Join(traits, "、"))
	}
	// 原话带时间戳：让模型知道哪句是旧的。
	// 只注入最近 notesForPrompt 条——存储可以留全部，但 system 每轮都进，
	// 165 句原话全塞进去既贵又把语气带跑。
	if len(u.Notes) > 0 {
		start := 0
		if len(u.Notes) > notesForPrompt {
			start = len(u.Notes) - notesForPrompt
		}
		b.WriteString("。他说过：")
		parts := make([]string, 0, len(u.Notes)-start)
		for i := start; i < len(u.Notes); i++ {
			n := u.Notes[i]
			if i < len(u.NoteTimes) && !u.NoteTimes[i].IsZero() {
				parts = append(parts, fmt.Sprintf("「%s」(%s)", n, relTime(u.NoteTimes[i], now)))
			} else {
				parts = append(parts, "「"+n+"」")
			}
		}
		b.WriteString(strings.Join(parts, "；"))
	}
	if line := u.ProfileLine(); line != "" {
		b.WriteString("。印象：")
		b.WriteString(line)
	}
	// 点评不再写进记忆描述（用户要求去掉）：保留 Verdict 字段只为兼容旧数据，不参与输出。
	b.WriteString("。")
	return b.String()
}

// Flush 落盘（脏了才写）。
func (m *Memory) Flush() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.dirty || m.path == "" {
		m.dirty = false
		return nil
	}
	list := make([]*UserMemory, 0, len(m.users))
	for _, u := range m.users {
		list = append(list, u)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UID < list[j].UID })
	raw, err := json.MarshalIndent(map[string]any{"version": 1, "users": list}, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	m.dirty = false
	return nil
}

// Count 已记录的用户数（观测/测试用）。
func (m *Memory) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.users)
}

// SetVerdict 保留以兼容旧调用；点评功能已下线，新回复不再产出点评。
func (m *Memory) SetVerdict(uid int64, verdict string) {
	verdict = strings.TrimSpace(verdict)
	if uid == 0 || verdict == "" {
		return
	}
	if r := []rune(verdict); len(r) > 40 {
		verdict = string(r[:40])
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[uid]
	if u == nil {
		u = &UserMemory{UID: uid, FirstSeen: time.Now()}
		m.users[uid] = u
	}
	u.Verdict = verdict
	m.dirty = true
}

// Lookup 取某个 QQ 号的记忆副本（不存在返回 false）。
func (m *Memory) Lookup(uid int64) (UserMemory, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[uid]
	if u == nil {
		return UserMemory{}, false
	}
	cp := *u
	cp.Notes = append([]string(nil), u.Notes...)
	return cp, true
}

// 好感度增减的事件权重（确定性规则，不调模型——省钱且可解释）。
const (
	AffinityPerChat      = 1  // 正常聊一轮
	AffinityPerAt        = 2  // 主动 @ 机器人
	AffinityPerInterrupt = -5 // 被"闭嘴/退下"打断
	AffinityPerCalm      = -8 // 被"@+冷静"强制冷静
)

// AffinityTier 把分数映射成档位标签（给 prompt 与后台看）。
func AffinityTier(v int) string {
	switch {
	case v <= -30:
		return "厌恶"
	case v < 0:
		return "看不顺眼"
	case v < 20:
		return "蝼蚁而已"
	case v < 50:
		return "勉强顺眼"
	case v < 80:
		return "还算识相"
	default:
		return "本王认了"
	}
}

// AddAffinity 调整好感度（-100~100 夹紧），返回调整后的值。
func (m *Memory) AddAffinity(uid int64, delta int) int {
	if uid == 0 || delta == 0 {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[uid]
	if u == nil {
		u = &UserMemory{UID: uid, FirstSeen: time.Now()}
		m.users[uid] = u
	}
	u.Affinity += delta
	if u.Affinity > 100 {
		u.Affinity = 100
	}
	if u.Affinity < -100 {
		u.Affinity = -100
	}
	m.dirty = true
	return u.Affinity
}

// ProfileLine 把记忆里存的画像压成一行人话。
func (u *UserMemory) ProfileLine() string {
	p := Profile{
		UID: u.UID, Nick: u.Nick, Sex: u.Sex, Age: u.Age, QQLevel: u.QQLevel,
		Sign: u.Sign, City: u.City, Digits: u.Digits, Avatar: u.Avatar,
	}
	if p.Digits == 0 {
		p.Digits = DigitsOf(u.UID)
	}
	return p.Line()
}

// SetProfile 把拉到的画像写进记忆（只覆盖非空字段，避免把已有信息抹掉）。
func (m *Memory) SetProfile(p Profile) {
	if p.UID == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[p.UID]
	if u == nil {
		u = &UserMemory{UID: p.UID, FirstSeen: time.Now()}
		m.users[p.UID] = u
	}
	if p.Nick != "" {
		u.Nick = p.Nick
	}
	if p.Remark != "" {
		u.Nick = p.Remark
	}
	if p.QQLevel > 0 {
		u.QQLevel = p.QQLevel
	}
	if p.Sign != "" {
		u.Sign = p.Sign
	}
	if p.Sex != "" {
		u.Sex = p.Sex
	}
	if p.Age > 0 {
		u.Age = p.Age
	}
	if p.City != "" || p.Province != "" {
		u.City = strings.TrimSpace(p.Province + p.City)
	}
	u.Digits = p.Digits
	if p.Avatar != "" {
		u.Avatar = p.Avatar
	}
	u.ProfileAt = time.Now()
	m.dirty = true
}

// relTime 把时间压成"人话"的相对说法（记忆里每轮都进 system，必须短）。
func relTime(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < 0:
		return "刚刚"
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	default:
		return t.Format("2006-01-02")
	}
}

// clockLabel 把时刻说成"凌晨 2 点 / 下午 3 点"。
func clockLabel(t time.Time) string {
	h := t.Hour()
	switch {
	case h < 5:
		return fmt.Sprintf("凌晨 %d 点", h)
	case h < 9:
		return fmt.Sprintf("早上 %d 点", h)
	case h < 12:
		return fmt.Sprintf("上午 %d 点", h)
	case h < 14:
		return fmt.Sprintf("中午 %d 点", h)
	case h < 18:
		return fmt.Sprintf("下午 %d 点", h)
	case h < 23:
		return fmt.Sprintf("晚上 %d 点", h)
	default:
		return "深夜 23 点"
	}
}

// ActivePattern 从作息直方图推断"这人什么时段出没"（样本太少就不说，避免瞎猜）。
func (u *UserMemory) ActivePattern() string {
	var total int32
	for _, v := range u.HourHist {
		total += v
	}
	if total < 3 {
		return ""
	}
	night, morning, noon := int32(0), int32(0), int32(0)
	for h := 0; h < 24; h++ {
		v := u.HourHist[h]
		switch {
		case h < 6 || h >= 23:
			night += v
		case h < 12:
			morning += v
		default:
			noon += v
		}
	}
	// 找峰值小时（并列取最早）
	peak, peakV := 0, int32(-1)
	for h := 0; h < 24; h++ {
		if u.HourHist[h] > peakV {
			peak, peakV = h, u.HourHist[h]
		}
	}
	ratio := func(v int32) float64 { return float64(v) / float64(total) }
	switch {
	case ratio(night) >= 0.5:
		return fmt.Sprintf("夜猫子（常在 %d 点出没）", peak)
	case ratio(morning) >= 0.5:
		return fmt.Sprintf("早起型（常在 %d 点出没）", peak)
	case ratio(noon) >= 0.8:
		return fmt.Sprintf("白天出没（常在 %d 点）", peak)
	default:
		return fmt.Sprintf("常在 %d 点出没", peak)
	}
}

// topicHints 话题关键词 → 特点标签：从原话里自动归纳兴趣，不依赖模型主动记。
// 阈值取 2 次——一次可能只是随口，两次以上才算"这人常聊这个"。
var topicHints = []struct{ kw, trait string }{
	{"改枪", "研究改枪"},
	{"配装", "研究配装"},
	{"任务", "常聊赛季任务"},
	{"密码", "常问每日密码"},
	{"排位", "打排位"},
	{"干员", "研究干员"},
	{"点位", "记点位"},
	{"撤离", "研究撤离路线"},
	{"价格", "盯行情"},
	{"钥匙", "关心钥匙房"},
}

// deriveTraits 从已有数据**自动归纳**特点（不写盘、每次现算）。
//
// 为什么需要：Traits 原本只有模型主动调 remember_trait 才会写，实测 8 个用户里
// 只有 1 个有——模型很少主动记。但"话多话少""常聊什么"是**能从数据直接推导**的
// 事实，不该指望模型。作息类（夜猫子/早起）仍由 ActivePattern 单独输出，
// 这里只补它不覆盖的维度，避免 Describe 里重复。
func (u *UserMemory) deriveTraits() []string {
	var out []string
	// 1) 话量档位：常客/话痨/新面孔
	switch {
	case u.Count >= 200:
		out = append(out, "话痨")
	case u.Count >= 50:
		out = append(out, "常客")
	case u.Count > 0 && u.Count <= 2:
		out = append(out, "新面孔")
	}
	// 2) 话题偏好：累计命中 ≥2 次（长期口径，不受 Notes 裁剪影响）
	for _, h := range topicHints {
		if u.TopicHits[h.kw] >= 2 {
			out = append(out, h.trait)
		}
	}
	return out
}

// mergeTraits 合并自动归纳与手记特点：自动在前、手记在后，去重，总量限 6。
func mergeTraits(auto, manual []string) []string {
	seen := make(map[string]bool, len(auto)+len(manual))
	out := make([]string, 0, len(auto)+len(manual))
	for _, list := range [][]string{auto, manual} {
		for _, t := range list {
			t = strings.TrimSpace(t)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) > 6 {
		out = out[:6]
	}
	return out
}

// AddTrait 给某人加一个特征标签（去重、限量 6 个、单个 ≤12 字）。
//
// 与 Notes 的区别：Notes 是"他说过的原话"，Traits 是"归纳出的特点"，
// 后者更省 token，也更适合放进 system 让模型快速建立印象。
func (m *Memory) AddTrait(uid int64, trait string) {
	trait = strings.TrimSpace(trait)
	if uid == 0 || trait == "" {
		return
	}
	if r := []rune(trait); len(r) > 12 {
		trait = string(r[:12])
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[uid]
	if u == nil {
		u = &UserMemory{UID: uid, FirstSeen: time.Now()}
		m.users[uid] = u
	}
	for _, t := range u.Traits {
		if t == trait {
			return
		}
	}
	u.Traits = append(u.Traits, trait)
	if len(u.Traits) > 6 {
		u.Traits = u.Traits[len(u.Traits)-6:]
	}
	m.dirty = true
}
