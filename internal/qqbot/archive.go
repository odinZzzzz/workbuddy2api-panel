// archive.go 聊天记录归档：定时从 OneBot 拉历史消息，按 message_id 去重后追加到 JSONL。
//
// 为什么需要：NapCat 只保留滚动窗口（实测群 1169 条 / 约 8 天，私聊 99 条），
// 更早的会被淘汰且翻不回来。bot 自己的记忆（users.json）只存"在场时听到的"、
// 每句还截断到 60 字，不能当聊天记录用。
//
// 设计取舍：
//   - **JSONL 追加**而不是整文件重写：归档只增不改，追加写不会因为进程崩溃丢历史。
//   - **message_id 去重**：OneBot 每次返回的是"最近 N 条"，重复拉不可避免。
//   - **启动时建内存索引**：查询走内存（万级条数毫秒级），写入走磁盘追加。
//   - 不做分页回溯：实测 message_seq 游标翻到缓存起点就 0 条，拉多少算多少。
package qqbot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ArchiveRecord 一条归档消息（只留检索需要的字段，不存原始 OneBot 段）。
type ArchiveRecord struct {
	MessageID int64  `json:"message_id"`
	Time      int64  `json:"time"` // Unix 秒
	GroupID   int64  `json:"group_id,omitempty"`
	UserID    int64  `json:"user_id"`
	Nick      string `json:"nick,omitempty"`
	Text      string `json:"text"`
}

// ArchiveQuery 查询条件（零值字段表示不限制）。
type ArchiveQuery struct {
	Keyword string // 文本包含（不区分大小写）
	UserID  int64  // 只看某人
	GroupID int64  // 只看某群
	Since   int64  // Unix 秒下限（含）
	Until   int64  // Unix 秒上限（含）
	Limit   int    // 最多返回多少条（默认 50，从新到旧）
}

// Archive 归档库。
type Archive struct {
	mu      sync.Mutex
	path    string
	api     string
	token   string
	groups  []int64
	records []ArchiveRecord // 内存索引（按 Time 升序）
	seen    map[int64]struct{}
	client  *http.Client

	syncMu   sync.Mutex // 串行化 Sync，避免两次并发拉取重复写
	lastSync time.Time
	lastErr  string
	added    int // 累计归档条数（观测用）
}

// OpenArchive 打开（或新建）归档库。path 为空 = 纯内存（测试用）。
func OpenArchive(path, api, token string, groups []int64) (*Archive, error) {
	a := &Archive{
		path:   path,
		api:    strings.TrimRight(api, "/"),
		token:  token,
		groups: groups,
		seen:   make(map[int64]struct{}),
		client: &http.Client{Timeout: 30 * time.Second},
	}
	if path == "" {
		return a, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("archive: 创建目录: %w", err)
	}
	if err := a.load(); err != nil {
		return nil, err
	}
	return a, nil
}

// load 从 JSONL 恢复索引（启动时一次）。
func (a *Archive) load() error {
	f, err := os.Open(a.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("archive: 打开 %s: %w", a.path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20) // 单行上限 1MB，防超长消息把 scanner 撑爆
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r ArchiveRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			continue // 坏行跳过（归档是只增日志，不能让一行损坏挡住整个启动）
		}
		if r.MessageID == 0 {
			continue
		}
		if _, dup := a.seen[r.MessageID]; dup {
			continue
		}
		a.seen[r.MessageID] = struct{}{}
		a.records = append(a.records, r)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("archive: 读取 %s: %w", a.path, err)
	}
	sort.Slice(a.records, func(i, j int) bool { return a.records[i].Time < a.records[j].Time })
	a.added = len(a.records)
	return nil
}

// Count 已归档条数。
func (a *Archive) Count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.records)
}

// Stats 观测用快照。
func (a *Archive) Stats() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	groups := map[int64]int{}
	for _, r := range a.records {
		groups[r.GroupID]++
	}
	var first, last int64
	if len(a.records) > 0 {
		first = a.records[0].Time
		last = a.records[len(a.records)-1].Time
	}
	return map[string]any{
		"count":     len(a.records),
		"path":      a.path,
		"first_ts":  first,
		"last_ts":   last,
		"by_group":  groups,
		"last_sync": a.lastSync.Format(time.RFC3339),
		"last_err":  a.lastErr,
	}
}

// Sync 拉一次历史并追加。返回本次新增条数。
func (a *Archive) Sync() (int, error) {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()

	if a.api == "" {
		return 0, fmt.Errorf("archive: onebot api 未配置")
	}
	// 拉取上限：实测群 1169 条封顶，传更大也只给这些。首跑用它拿满基线。
	const fetchCount = 5000
	var fetched []ArchiveRecord
	var firstErr error
	for _, gid := range a.groups {
		recs, err := a.fetchGroup(gid, fetchCount)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("群 %d: %w", gid, err)
			}
			continue
		}
		fetched = append(fetched, recs...)
	}

	added := a.appendRecords(fetched)

	a.mu.Lock()
	a.lastSync = time.Now()
	a.added += added
	if firstErr != nil {
		a.lastErr = firstErr.Error()
	} else {
		a.lastErr = ""
	}
	a.mu.Unlock()
	return added, firstErr
}

// fetchGroup 拉某群最近 count 条历史。
func (a *Archive) fetchGroup(groupID int64, count int) ([]ArchiveRecord, error) {
	payload := map[string]any{"group_id": groupID, "count": count}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.api+"/get_group_msg_history", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var env struct {
		Status  string `json:"status"`
		Retcode int    `json:"retcode"`
		Message string `json:"message"`
		Data    struct {
			Messages []struct {
				MessageID   int64  `json:"message_id"`
				Time        int64  `json:"time"`
				GroupID     int64  `json:"group_id"`
				UserID      int64  `json:"user_id"`
				RawMessage  string `json:"raw_message"`
				MessageType string `json:"message_type"`
				Sender      struct {
					Nickname string `json:"nickname"`
					Card     string `json:"card"`
				} `json:"sender"`
			} `json:"messages"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return nil, fmt.Errorf("解析响应: %w", err)
	}
	if env.Status != "ok" && env.Retcode != 0 {
		return nil, fmt.Errorf("OneBot 返回 status=%s retcode=%d msg=%s", env.Status, env.Retcode, env.Message)
	}
	out := make([]ArchiveRecord, 0, len(env.Data.Messages))
	for _, m := range env.Data.Messages {
		if m.MessageID == 0 {
			continue
		}
		nick := m.Sender.Card
		if nick == "" {
			nick = m.Sender.Nickname
		}
		gid := m.GroupID
		if gid == 0 {
			gid = groupID
		}
		out = append(out, ArchiveRecord{
			MessageID: m.MessageID,
			Time:      m.Time,
			GroupID:   gid,
			UserID:    m.UserID,
			Nick:      nick,
			Text:      strings.TrimSpace(m.RawMessage),
		})
	}
	return out, nil
}

// appendRecords 去重后追加到内存索引与磁盘，返回新增条数。
func (a *Archive) appendRecords(recs []ArchiveRecord) int {
	if len(recs) == 0 {
		return 0
	}
	a.mu.Lock()
	fresh := make([]ArchiveRecord, 0, len(recs))
	for _, r := range recs {
		if r.MessageID == 0 {
			continue
		}
		if _, dup := a.seen[r.MessageID]; dup {
			continue
		}
		a.seen[r.MessageID] = struct{}{}
		fresh = append(fresh, r)
	}
	if len(fresh) == 0 {
		a.mu.Unlock()
		return 0
	}
	a.records = append(a.records, fresh...)
	path := a.path
	a.mu.Unlock()

	// 按时间升序落盘（拉回来的顺序可能是新→旧）
	sort.Slice(fresh, func(i, j int) bool { return fresh[i].Time < fresh[j].Time })
	if path != "" {
		if err := appendJSONL(path, fresh); err != nil {
			log.Printf("[archive] 落盘失败（内存索引已更新）: %v", err)
		}
	}
	// 保持整体有序（新批次通常比已有记录更新，append 后再排一次代价很小）
	a.mu.Lock()
	sort.Slice(a.records, func(i, j int) bool { return a.records[i].Time < a.records[j].Time })
	a.mu.Unlock()
	return len(fresh)
}

// appendJSONL 追加写（O_APPEND，崩溃不丢已写部分）。
func appendJSONL(path string, recs []ArchiveRecord) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			continue
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			return err
		}
	}
	return w.Flush()
}

// Query 按条件检索（从新到旧），最多 Limit 条。
func (a *Archive) Query(q ArchiveQuery) []ArchiveRecord {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	kw := strings.ToLower(strings.TrimSpace(q.Keyword))

	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]ArchiveRecord, 0, limit)
	// records 按时间升序，从后往前取"最新优先"
	for i := len(a.records) - 1; i >= 0 && len(out) < limit; i-- {
		r := a.records[i]
		if q.UserID != 0 && r.UserID != q.UserID {
			continue
		}
		if q.GroupID != 0 && r.GroupID != q.GroupID {
			continue
		}
		if q.Since != 0 && r.Time < q.Since {
			continue
		}
		if q.Until != 0 && r.Time > q.Until {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(r.Text), kw) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Start 定时归档（阻塞，供 safego.Go 使用）。interval <= 0 时不启动。
func (a *Archive) Start(interval time.Duration) {
	if interval <= 0 || a.api == "" {
		return
	}
	// 启动即跑一次：首跑把 NapCat 缓存窗口（约 1169 条）全捞进来当基线。
	if n, err := a.Sync(); err != nil {
		log.Printf("[archive] 首次归档失败: %v", err)
	} else if n > 0 {
		log.Printf("[archive] 首次归档 %d 条（基线）", n)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for range t.C {
		n, err := a.Sync()
		if err != nil {
			log.Printf("[archive] 定时归档失败: %v", err)
			continue
		}
		if n > 0 {
			log.Printf("[archive] 新增 %d 条", n)
		}
	}
}
