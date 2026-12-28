// agenda.go —— 未完成的议程：让自省跨小时、跨重启有连续性。
//
// 现状痛点（实测 23:35 / 00:35 两次自省）：跑满 150 轮预算，answer 只剩
// `<｜｜DSML｜｜ calls>`，下个整点又从「自己找件事」重新开始，等于每小时失忆一次。
//
// 这里存的是「撞硬顶/预算时还没做完的活」：goal + 试过什么 + 卡在哪 + 下一步线索。
// 下一轮自省先消费 open 条目，而不是从零开始。JSONL 追加、坏行跳过、按 id 去重，
// 与 archive.jsonl 同构，supervisor 拉起后从盘上恢复。
package qqbot

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// AgendaItem 一条未完成（或已完成）的议程。
type AgendaItem struct {
	ID        string   `json:"id"`
	Goal      string   `json:"goal"`
	Tried     []string `json:"tried,omitempty"`
	Blocker   string   `json:"blocker,omitempty"`
	NextHint  string   `json:"next_hint,omitempty"`
	Due       string   `json:"due,omitempty"`
	State     string   `json:"state"` // open | done
	CreatedAt string   `json:"created_at"`
	Attempts  int      `json:"attempts,omitempty"`
}

// Agenda 议程库（内存索引 + 追加落盘）。
type Agenda struct {
	mu    sync.Mutex
	path  string
	items []AgendaItem
	index map[string]int
}

// OpenAgenda 打开议程库。path 为空表示纯内存（测试用）。
func OpenAgenda(path string) *Agenda {
	a := &Agenda{path: path, index: map[string]int{}}
	if path == "" {
		return a
	}
	f, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[qqbot] [agenda] 打开失败（按空处理）: %v", err)
		}
		return a
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var it AgendaItem
		if json.Unmarshal([]byte(line), &it) != nil || it.ID == "" {
			continue // 坏行跳过，绝不挡住启动
		}
		if pos, ok := a.index[it.ID]; ok {
			a.items[pos] = it // 同 id 后写覆盖（state 变更）
			continue
		}
		a.index[it.ID] = len(a.items)
		a.items = append(a.items, it)
	}
	return a
}

// Add 写一条 open 议程（同 goal 已 open 时不重复写，避免每轮撞顶堆一堆）。
func (a *Agenda) Add(goal, blocker, nextHint string, tried []string, due time.Time) {
	if a == nil || strings.TrimSpace(goal) == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, it := range a.items {
		if it.State == "open" && it.Goal == goal {
			return
		}
	}
	it := AgendaItem{
		ID:        fmt.Sprintf("a-%s-%d", time.Now().Format("20060102-150405"), len(a.items)+1),
		Goal:      truncateRunes(strings.TrimSpace(goal), 200),
		Tried:     tried,
		Blocker:   truncateRunes(blocker, 200),
		NextHint:  truncateRunes(nextHint, 200),
		State:     "open",
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	if !due.IsZero() {
		it.Due = due.Format(time.RFC3339)
	}
	a.appendLocked(it)
	log.Printf("[qqbot] [agenda] 新增断点 %s: %s", it.ID, truncateRunes(it.Goal, 60))
}

// Defer 更新原议程而非创建副本；失败后指数退避，最多 6 小时。
func (a *Agenda) Defer(id, goal, blocker, hint string, tried []string) {
	if a == nil {
		return
	}
	goal = truncateRunes(strings.TrimSpace(goal), 200)
	if goal == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var it AgendaItem
	if pos, ok := a.index[id]; ok {
		it = a.items[pos]
	}
	if it.ID == "" {
		for _, candidate := range a.items {
			if candidate.State == "open" && candidate.Goal == goal {
				it = candidate
				break
			}
		}
	}
	if it.ID == "" {
		it = AgendaItem{ID: fmt.Sprintf("a-%d-%d", time.Now().UnixNano(), len(a.items)+1), Goal: goal, CreatedAt: time.Now().Format(time.RFC3339)}
	}
	it.State = "open"
	it.Attempts++
	delay := 15 * time.Minute
	for n := 1; n < it.Attempts && delay < 6*time.Hour; n++ {
		delay *= 2
	}
	if delay > 6*time.Hour {
		delay = 6 * time.Hour
	}
	it.Due = time.Now().Add(delay).Format(time.RFC3339)
	it.Blocker = truncateRunes(blocker, 200)
	it.NextHint = truncateRunes(hint, 200)
	if len(tried) > 0 {
		it.Tried = append([]string(nil), tried...)
	}
	a.appendLocked(it)
}

// appendLocked 落盘 + 更新索引（调用方持锁）。
func (a *Agenda) appendLocked(it AgendaItem) {
	if pos, ok := a.index[it.ID]; ok {
		a.items[pos] = it
	} else {
		a.index[it.ID] = len(a.items)
		a.items = append(a.items, it)
	}
	if a.path == "" {
		return
	}
	raw, err := json.Marshal(it)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o755); err != nil {
		log.Printf("[qqbot] [agenda] 建目录失败: %v", err)
		return
	}
	f, err := os.OpenFile(a.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("[qqbot] [agenda] 追加失败: %v", err)
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// Done 把一条议程标成完成（追加一条同 id 的 done 记录，保持 append-only）。
func (a *Agenda) Done(id string) {
	if a == nil || id == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	pos, ok := a.index[id]
	if !ok {
		return
	}
	it := a.items[pos]
	if it.State == "done" {
		return
	}
	it.State = "done"
	a.appendLocked(it)
}

// NextOpen 返回最该先做的一条 open 议程（due 最早的优先，其次先创建的）。
func (a *Agenda) NextOpen() (AgendaItem, bool) {
	if a == nil {
		return AgendaItem{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var best AgendaItem
	found := false
	for _, it := range a.items {
		if it.State != "open" {
			continue
		}
		if it.Due != "" {
			due, err := time.Parse(time.RFC3339, it.Due)
			if err != nil || time.Now().Before(due) {
				continue
			}
		}
		if !found || agendaLess(it, best) {
			best, found = it, true
		}
	}
	return best, found
}

func agendaLess(x, y AgendaItem) bool {
	if x.Due != "" && y.Due != "" && x.Due != y.Due {
		return x.Due < y.Due
	}
	if x.Due != "" && y.Due == "" {
		return true
	}
	return x.CreatedAt < y.CreatedAt
}

// All 返回全部（面板/测试用，按创建时间倒序）。
func (a *Agenda) All() []AgendaItem {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := append([]AgendaItem(nil), a.items...)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// Prompt 把一条 agenda 压成给模型看的续做指令。
func (it AgendaItem) Prompt() string {
	var sb strings.Builder
	sb.WriteString("【上轮没做完，接着做】\n")
	fmt.Fprintf(&sb, "目标：%s\n", it.Goal)
	if len(it.Tried) > 0 {
		sb.WriteString("已经试过：\n")
		for _, t := range it.Tried {
			fmt.Fprintf(&sb, "- %s\n", truncateRunes(t, 120))
		}
	}
	if it.Blocker != "" {
		fmt.Fprintf(&sb, "卡在：%s\n", it.Blocker)
	}
	if it.NextHint != "" {
		fmt.Fprintf(&sb, "下一步线索：%s\n", it.NextHint)
	}
	sb.WriteString("别重新找事。做成了就 remember_solution 存卡；确实走不通就写清为什么。")
	return sb.String()
}

// agendaPath 由配置里的 MemoryFile/ArchivePath 推 data 目录，默认 data/agenda.jsonl。
func agendaPath(cfg Config) string {
	base := cfg.ArchivePath
	if base == "" {
		base = cfg.MemoryFile
	}
	if dir := filepath.Dir(base); dir != "" && dir != "." {
		return filepath.Join(dir, "agenda.jsonl")
	}
	return "data/agenda.jsonl"
}
