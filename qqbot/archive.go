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
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/qqbot/internal/safego"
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
	// PrivateOnly 只看私聊记录（GroupID == 0）。私聊里查历史必须置位，
	// 否则会把所有群聊内容带进私聊——那是隐私泄漏，不只是体验问题。
	PrivateOnly bool
	Since       int64 // Unix 秒下限（含）
	Until       int64 // Unix 秒上限（含）
	Limit       int   // 最多返回多少条（默认 50，从新到旧）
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

	// ch 实时归档的投递队列（非阻塞）。设计取舍：
	//   - /onebot 收到消息**不能**等磁盘写完再回 200，否则归档慢会拖慢回复；
	//   - 每条消息起一个 goroutine 又太碎（刷屏时成百上千个）；
	//   - 所以用带缓冲 channel + 单 worker 批量落盘：投递 O(1) 非阻塞，落盘批量。
	// 缓冲满时**丢弃**并计数——归档是可容忍少量丢失的旁路，定时 Sync 会兜底补。
	ch      chan ArchiveRecord
	dropped atomic.Int64
	closed  atomic.Bool
}

// archiveQueueSize 实时归档队列容量（约等于几百条消息的突发）。
const archiveQueueSize = 2048

// archiveBatch 攒够多少条就落一次盘。
const archiveBatch = 64

// OpenArchive 打开（或新建）归档库。path 为空 = 纯内存（测试用）。
func OpenArchive(path, api, token string, groups []int64) (*Archive, error) {
	a := &Archive{
		path:   path,
		api:    strings.TrimRight(api, "/"),
		token:  token,
		groups: groups,
		seen:   make(map[int64]struct{}),
		client: &http.Client{Timeout: 30 * time.Second},
		ch:     make(chan ArchiveRecord, archiveQueueSize),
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

// ObserveEvent 实时归档一条消息（事件驱动主路径）。
//
// 与定时 Sync 的关系：**主路径是这里**——消息一进 /onebot 就落库，零延迟、零重复拉取。
// 定时 Sync 退化为兜底，只补 bot 重启/断线期间漏掉的那段。
func (a *Archive) ObserveEvent(ev *Event) {
	if ev == nil || ev.MessageID == 0 || a.closed.Load() {
		return
	}
	ts := ev.Time
	if ts <= 0 {
		ts = time.Now().Unix() // 上游没给 time（异常事件）时用本地时间，别丢这条
	}
	nick := ev.Sender.Card
	if nick == "" {
		nick = ev.Sender.Nickname
	}
	rec := ArchiveRecord{
		MessageID: ev.MessageID,
		Time:      ts,
		GroupID:   ev.GroupID,
		UserID:    ev.UserID,
		Nick:      nick,
		Text:      strings.TrimSpace(ev.RawMessage),
	}
	// 非阻塞投递：队列满就丢（并计数），绝不阻塞消息处理。
	select {
	case a.ch <- rec:
	default:
		a.dropped.Add(1)
	}
}

// consume 单 worker：批量消费实时队列并落盘（由 Start 启动）。
func (a *Archive) consume() {
	batch := make([]ArchiveRecord, 0, archiveBatch)
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	flush := func() {
		if len(batch) == 0 {
			return
		}
		a.appendRecords(batch)
		batch = batch[:0]
	}
	for {
		select {
		case rec, ok := <-a.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, rec)
			if len(batch) >= archiveBatch {
				flush()
			}
		case <-t.C:
			flush() // 低频时也别让消息在内存里躺太久（崩溃会丢）
		}
	}
}

// Dropped 因队列满被丢弃的条数（观测用；非零说明突发太猛或落盘太慢）。
func (a *Archive) Dropped() int64 { return a.dropped.Load() }

// Close 停止实时队列并落盘剩余（优雅退出用）。
func (a *Archive) Close() {
	if a.closed.Swap(true) {
		return
	}
	close(a.ch)
}

// Sync 拉一次历史并追加。返回本次新增条数。
func (a *Archive) Sync() (int, error) {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()

	if a.api == "" {
		return 0, fmt.Errorf("archive: onebot api 未配置")
	}
	// 拉取上限：**只补最近 100 条**，不要全量重扫。
	//
	// 血的教训（2026-11-07）：原来传 5000，NapCat 要逐条解析消息段（语音还要单独取
	// URL），一次解析 900+ 条直接把连接池打满——日志报 `Maximum number of clients
	// reached` + `GetGroupPttUrl undefined`，客户端异常退出，QQ 掉登录态并被风控，
	// bot 整整 15 小时没响应。
	// 现在实时归档是主路径（事件驱动），兜底 Sync 只需补"上次之后漏的那几条"，
	// 100 条足够覆盖几分钟到几小时的断档。
	const fetchCount = 100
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
	// message_seq 必须显式给：NapCat 1.5.7（安卓 Termux 包）的 schema 里它是
	// required，缺了直接 400 "must have required property 'message_seq'"；
	// 新版当成可选。传 0 的语义是「从最新往前数 count 条」，两边都认，
	// 所以统一带上，别依赖版本差异。
	payload := map[string]any{"group_id": groupID, "count": count, "message_seq": 0}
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
	// 保持整体有序。实时归档时新记录通常比已有都新（直接 append 就有序），
	// 只有兜底 Sync 一次灌入历史批次才需要重排——避免每条消息都 O(n log n)。
	a.mu.Lock()
	n := len(a.records)
	needSort := n > len(fresh) && a.records[n-len(fresh)-1].Time > a.records[n-len(fresh)].Time
	if needSort {
		sort.Slice(a.records, func(i, j int) bool { return a.records[i].Time < a.records[j].Time })
	}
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
		if q.PrivateOnly && r.GroupID != 0 {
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
	// 实时归档 worker：与定时兜底并行跑。
	safego.Go("archive consume", a.consume)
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
