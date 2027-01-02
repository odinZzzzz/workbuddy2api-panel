// Package reqlog 记录脱敏的请求级指标与可选 JSONL 归档。
//
// 内存指标有界保存最近 100 条并维护进程级计数；磁盘归档只写请求元数据，
// 不写提示词、响应正文、Authorization 或其它凭证。可选的调用来源（客户端 IP /
// User-Agent，见 Event.ClientIP/UserAgent）由 server 按配置开关决定是否填充。
// 归档队列满时丢弃并计数，不允许日志写盘阻塞模型请求。
package reqlog

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	recentLimit     = 100
	defaultFileMax  = int64(16 << 20)
	defaultQueue    = 1024
	defaultReadMax  = 1000
	archiveFileGlob = "requests-*.jsonl"

	// 请求速率窗口：短窗口回答"现在多少 QPS"，60 秒窗口平滑抖动。
	qpsShortSeconds = 10
	qpsLongSeconds  = 60

	// 分钟时序：内存与落盘保留 24 小时，Snapshot 只返回最近 60 分钟，
	// 避免面板每 5 秒轮询时把整天的点都塞进响应。
	seriesRetentionMinutes = 24 * 60
	seriesSnapshotMinutes  = 60
	seriesVersion          = 1
	seriesFileName         = "request-series.json"
)

// 分钟时序的对外查询窗口：默认 60 分钟，最多 24 小时（与内存/落盘保留一致）。
const (
	SeriesDefaultMinutes = seriesSnapshotMinutes
	SeriesMaxMinutes     = seriesRetentionMinutes
)

// NewRequestID 生成不含用户信息的本地请求 ID。
func NewRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("req-%x", b[:])
	}
	return fmt.Sprintf("req-%d", time.Now().UnixNano())
}

const (
	OutcomeSuccess     = "success"
	OutcomeHTTPError   = "http_error"
	OutcomeStreamError = "stream_error"
	OutcomeInterrupted = "interrupted"
)

// Config 归档参数。Enabled=false 时仍保留内存指标。
type Config struct {
	Dir           string
	Enabled       bool
	RetentionDays int
	MaxBytes      int64
	FileMaxBytes  int64
	QueueSize     int
}

// Event 是一条脱敏请求记录。Account 只保存“昵称(uid8)”标签，不保存完整 UID。
//
// ClientIP / UserAgent 是**调用来源**：面板「运行日志」用它回答"这条请求是谁打进来的"。
// 二者由 server 侧按 logging.request_client_info 开关决定是否填充（关掉即保持空串，
// 归档里不会出现来源字段）——来源信息比 token 计数敏感，运营可自行决定是否落盘。
// 仍然不写提示词、响应正文、Authorization 或其它凭证。
type Event struct {
	Time       time.Time `json:"time"` // 请求开始时间，用于明细、日期归档及筛选
	RequestID  string    `json:"request_id"`
	Path       string    `json:"path"`
	Account    string    `json:"account,omitempty"`
	Model      string    `json:"model,omitempty"`
	Status     int       `json:"status"`
	OK         bool      `json:"ok"`
	Outcome    string    `json:"outcome"`
	DurationMs int64     `json:"duration_ms"`
	TTFBMs     int64     `json:"ttfb_ms,omitempty"`
	// Timing 只在实际计时的请求上出现；历史记录和没有首帧的请求不伪造零耗时。
	Timing           *Timing `json:"timing,omitempty"`
	ErrorCode        string  `json:"error_code,omitempty"` // 固定分类，不记录上游正文或凭据
	Attempts         int     `json:"attempts,omitempty"`
	PromptTokens     int64   `json:"prompt_tokens,omitempty"`
	CompletionTokens int64   `json:"completion_tokens,omitempty"`
	TotalTokens      int64   `json:"total_tokens,omitempty"`
	Credit           float64 `json:"credit,omitempty"`
	HasCredit        bool    `json:"credit_known"`
	// CacheHitTokens / CacheMissTokens 上游前缀缓存命中/未命中 token（issue #92）。
	// 上游未回该维度时两者皆零值省略；hit=0 + miss>0 即整段未命中。
	CacheHitTokens  int64  `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int64  `json:"cache_miss_tokens,omitempty"`
	ClientIP        string `json:"client_ip,omitempty"`
	UserAgent       string `json:"user_agent,omitempty"`
	// RepairLevel / RepairSeg 本次请求被 11-128 修复阶梯救回来的级别与段指纹。
	// 0 = 没做过结构级修复。**只记级别与 8 位指纹，不记任何提示词原文**——它回答的是
	// 「这一行为什么和平时不一样」，不是「用户说了什么」。
	RepairLevel int    `json:"repair_level,omitempty"`
	RepairSeg   string `json:"repair_seg,omitempty"`
}

// Filter 用于从归档中筛选最近记录。字符串字段一律「包含」匹配（大小写不敏感），
// 便于面板用一段 IP 前缀或 UA 片段捞请求；From/To 是闭区间（零值 = 该侧不设界），
// 供「今天 / 近 7 天 / 自定义区间」这类时间查询使用。
type Filter struct {
	Outcome   string
	Account   string
	Model     string
	ClientIP  string
	UserAgent string
	From      time.Time
	To        time.Time
}

// ArchiveStats 归档存储状态。
type ArchiveStats struct {
	Enabled       bool   `json:"enabled"`
	Dir           string `json:"dir,omitempty"`
	Files         int    `json:"files"`
	Bytes         int64  `json:"bytes"`
	DroppedWrites uint64 `json:"dropped_writes"`
	LastError     string `json:"last_error,omitempty"`
}

// Snapshot 一次面板读取的完整指标快照。
type Snapshot struct {
	StartedAt       time.Time     `json:"started_at"`
	Completed       int64         `json:"completed"`
	InFlight        int64         `json:"in_flight"`
	InFlightPeak    int64         `json:"in_flight_peak"`
	Models          []ModelFlight `json:"models"`
	GlobalKey       Flight        `json:"global_key"`
	Inference       Inference     `json:"inference"`
	Succeeded       int64         `json:"succeeded"`
	Failed          int64         `json:"failed"`
	SuccessRate     float64       `json:"success_rate"`
	HTTPSuccessRate float64       `json:"http_success_rate"`
	AvgDurationMs   float64       `json:"avg_duration_ms"`
	// QPS 是最近 10 秒完成请求数 / 10；QPS1m 是最近 60 秒 / 60。
	// 速率、峰值和分钟时序均按 Record 记账时刻统计，不按请求开始时间统计。
	QPS     float64 `json:"qps"`
	QPS1m   float64 `json:"qps_1m"`
	QPSPeak float64 `json:"qps_peak"` // 进程启动以来任一整秒的最大完成数
	// Series 为最近 60 分钟的分钟级聚合（升序；当前分钟可能是部分数据）。
	Series  []SeriesPoint `json:"series"`
	Recent  []Event       `json:"recent"`
	Archive ArchiveStats  `json:"archive"`
}

// SeriesPoint 一个分钟级的请求/延迟/错误率聚合点。
type SeriesPoint struct {
	T             string  `json:"t"` // 本地时间 2006-01-02T15:04
	Requests      int64   `json:"requests"`
	Errors        int64   `json:"errors"`
	ErrorRate     float64 `json:"error_rate"` // 失败请求占比（0-100）
	AvgDurationMs float64 `json:"avg_duration_ms"`
	MaxDurationMs int64   `json:"max_duration_ms,omitempty"`
}

type qpsBucket struct {
	sec   int64
	count int64
}

type seriesAcc struct {
	requests      int64
	errors        int64
	durationSumMs int64
	maxDurationMs int64
}

type seriesDiskPoint struct {
	Minute        int64 `json:"minute"` // Unix 分钟
	Requests      int64 `json:"requests"`
	Errors        int64 `json:"errors"`
	DurationSumMs int64 `json:"duration_sum_ms"`
	MaxDurationMs int64 `json:"max_duration_ms,omitempty"`
}

type seriesFile struct {
	Version int               `json:"version"`
	Points  []seriesDiskPoint `json:"points"`
}

// Recorder 并发安全的有界请求指标与归档记录器。
type Recorder struct {
	mu           sync.Mutex
	started      time.Time
	inFlight     int64
	inFlightPeak int64
	models       map[string]*Flight
	globalKey    Flight
	inference    Inference
	completed    int64
	succeeded    int64
	httpSuccess  int64
	durationSum  int64
	recent       []Event
	archive      *archiveWriter

	now        func() time.Time
	qpsSec     [qpsLongSeconds]qpsBucket
	qpsPeakSec int64
	series     map[int64]*seriesAcc
	// lastSeriesMinute 是已见过的最大分钟；换到新分钟时触发一次落盘与过期清理。
	lastSeriesMinute int64
	seriesPath       string
	persistMu        sync.Mutex
	persistCh        chan struct{}
	persistStop      chan struct{}
	persistDone      chan struct{}
	persistCloseOnce sync.Once
}

// New 创建记录器；Dir 为空或 Enabled=false 时只启用内存指标。
func New(cfg Config) *Recorder {
	if cfg.FileMaxBytes <= 0 {
		cfg.FileMaxBytes = defaultFileMax
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueue
	}
	r := &Recorder{
		started: time.Now(),
		now:     time.Now,
		recent:  make([]Event, 0, recentLimit),
		series:  make(map[int64]*seriesAcc),
	}
	r.archive = newArchiveWriter(cfg)
	if cfg.Enabled && strings.TrimSpace(cfg.Dir) != "" {
		r.seriesPath = filepath.Join(cfg.Dir, seriesFileName)
		r.loadSeries()
		r.persistCh = make(chan struct{}, 1)
		r.persistStop = make(chan struct{})
		r.persistDone = make(chan struct{})
		go r.seriesWriter()
	}
	return r
}

// Begin 标记一个请求进入处理。
func (r *Recorder) Begin() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.inFlight++
	r.inFlightPeak = max(r.inFlightPeak, r.inFlight)
	r.mu.Unlock()
}

// Record 记录一个请求完成事件并写入归档队列。
func (r *Recorder) Record(e Event) {
	if r == nil {
		return
	}
	if e.Outcome == "" {
		if e.Status == 200 && e.OK {
			e.Outcome = OutcomeSuccess
		} else {
			e.Outcome = OutcomeHTTPError
		}
	}
	r.mu.Lock()
	// 在锁内按完成记账顺序取时，避免迟到的长请求用旧开始时间覆盖当前秒桶。
	completedAt := r.nowTime()
	if e.Time.IsZero() {
		e.Time = completedAt
	}
	if r.inFlight > 0 {
		r.inFlight--
	}
	r.completed++
	if e.OK {
		r.succeeded++
	}
	if e.Status >= 200 && e.Status < 300 {
		r.httpSuccess++
	}
	r.durationSum += e.DurationMs
	r.recent = append([]Event{e}, r.recent...)
	if len(r.recent) > recentLimit {
		r.recent = r.recent[:recentLimit]
	}
	persistDue := r.observeMetricsLocked(e, completedAt.Unix())
	r.mu.Unlock()
	if r.archive != nil {
		r.archive.enqueue(e)
	}
	if persistDue {
		r.schedulePersist()
	}
}

// Snapshot 返回进程内指标和归档状态。
func (r *Recorder) Snapshot() Snapshot {
	if r == nil {
		return Snapshot{}
	}
	r.mu.Lock()
	now := r.nowTime()
	nowUnix := now.Unix()
	var shortCount, longCount int64
	for _, b := range r.qpsSec {
		if b.count == 0 || b.sec > nowUnix || b.sec <= nowUnix-qpsLongSeconds {
			continue
		}
		longCount += b.count
		if b.sec > nowUnix-qpsShortSeconds {
			shortCount += b.count
		}
	}
	s := Snapshot{
		StartedAt:    r.started,
		Completed:    r.completed,
		InFlight:     r.inFlight,
		InFlightPeak: r.inFlightPeak,
		Models:       r.modelFlightsLocked(),
		GlobalKey:    r.globalKey,
		Inference:    r.inference,
		Succeeded:    r.succeeded,
		QPS:          round2(float64(shortCount) / qpsShortSeconds),
		QPS1m:        round2(float64(longCount) / qpsLongSeconds),
		QPSPeak:      float64(r.qpsPeakSec),
		Series:       r.seriesPointsLocked(now.Unix()/60, seriesSnapshotMinutes),
		Recent:       append([]Event(nil), r.recent...),
	}
	if r.completed > 0 {
		s.Failed = r.completed - r.succeeded
		s.SuccessRate = round1(float64(r.succeeded) / float64(r.completed) * 100)
		s.HTTPSuccessRate = round1(float64(r.httpSuccess) / float64(r.completed) * 100)
		s.AvgDurationMs = float64(r.durationSum) / float64(r.completed)
	}
	r.mu.Unlock()
	if r.archive != nil {
		s.Archive = r.archive.stats()
	}
	return s
}

// ReadArchive 返回最近的归档事件（按时间倒序）。limit<=0 时回落 200，最大 1000。
func (r *Recorder) ReadArchive(limit int, filter Filter) ([]Event, error) {
	if r == nil || r.archive == nil {
		return nil, nil
	}
	return r.archive.read(limit, filter)
}

// Close 刷盘并停止后台归档。
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.stopPersistWriter()
	r.persistSeries()
	if r.archive == nil {
		return
	}
	r.archive.close()
}

// schedulePersist 只发一个合并信号；写盘由单独的 worker 完成，Record 不等待磁盘。
func (r *Recorder) schedulePersist() {
	if r.persistCh == nil {
		return
	}
	select {
	case r.persistCh <- struct{}{}:
	default: // 已有待写快照，合并即可
	}
}

func (r *Recorder) seriesWriter() {
	defer close(r.persistDone)
	for {
		select {
		case <-r.persistCh:
			r.persistSeries()
		case <-r.persistStop:
			return
		}
	}
}

func (r *Recorder) stopPersistWriter() {
	if r.persistStop == nil {
		return
	}
	r.persistCloseOnce.Do(func() {
		close(r.persistStop)
		<-r.persistDone
	})
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}

// observeMetricsLocked 更新 QPS 整秒桶与分钟聚合；返回 true 表示换到了新分钟，
// 调用方应在释放锁后落盘一次（磁盘 IO 不放在请求路径的互斥区里）。
func (r *Recorder) observeMetricsLocked(e Event, sec int64) bool {
	idx := int(sec % qpsLongSeconds)
	if idx < 0 {
		idx += qpsLongSeconds
	}
	b := &r.qpsSec[idx]
	if b.sec != sec {
		b.sec = sec
		b.count = 0
	}
	b.count++
	if b.count > r.qpsPeakSec {
		r.qpsPeakSec = b.count
	}

	minute := sec / 60
	if minute < 0 {
		minute = 0
	}
	acc := r.series[minute]
	if acc == nil {
		acc = &seriesAcc{}
		r.series[minute] = acc
	}
	acc.requests++
	if !e.OK {
		acc.errors++
	}
	acc.durationSumMs += e.DurationMs
	if e.DurationMs > acc.maxDurationMs {
		acc.maxDurationMs = e.DurationMs
	}

	if minute <= r.lastSeriesMinute {
		return false
	}
	// 首次有新事件以及每次跨到新分钟都落盘一次：最多一分钟一次小文件写入，
	// 进程被强杀时只可能丢当前分钟尚未触发的尾部样本。
	persistDue := true
	r.lastSeriesMinute = minute
	cutoff := minute - seriesRetentionMinutes + 1
	for m := range r.series {
		if m < cutoff {
			delete(r.series, m)
		}
	}
	return persistDue
}

// seriesPointsLocked 返回最近 limit 分钟内有点的分钟（升序）；当前分钟也包含。
func (r *Recorder) seriesPointsLocked(nowMinute int64, limit int) []SeriesPoint {
	if limit <= 0 {
		return []SeriesPoint{}
	}
	if limit > seriesRetentionMinutes {
		limit = seriesRetentionMinutes
	}
	start := nowMinute - int64(limit) + 1
	type item struct {
		minute int64
		acc    *seriesAcc
	}
	items := make([]item, 0, limit)
	for m, acc := range r.series {
		if m < start || m > nowMinute {
			continue
		}
		items = append(items, item{minute: m, acc: acc})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].minute < items[j].minute })
	out := make([]SeriesPoint, 0, len(items))
	for _, it := range items {
		out = append(out, seriesPoint(it.minute, it.acc))
	}
	return out
}

func seriesPoint(minute int64, acc *seriesAcc) SeriesPoint {
	p := SeriesPoint{
		T:             time.Unix(minute*60, 0).In(time.Local).Format("2006-01-02T15:04"),
		Requests:      acc.requests,
		Errors:        acc.errors,
		MaxDurationMs: acc.maxDurationMs,
	}
	if acc.requests > 0 {
		p.ErrorRate = round1(float64(acc.errors) / float64(acc.requests) * 100)
		p.AvgDurationMs = round1(float64(acc.durationSumMs) / float64(acc.requests))
	}
	return p
}

func (r *Recorder) nowTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Recorder) loadSeries() {
	if r.seriesPath == "" {
		return
	}
	raw, err := os.ReadFile(r.seriesPath)
	if err != nil {
		return // 首次启动没有文件是正常情况
	}
	var f seriesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		log.Printf("[reqlog] 时序文件损坏，忽略: %v", err)
		return
	}
	if f.Version != seriesVersion {
		log.Printf("[reqlog] 时序文件版本不支持，忽略: %d", f.Version)
		return
	}
	nowMinute := r.nowTime().Unix() / 60
	cutoff := nowMinute - seriesRetentionMinutes + 1
	for _, p := range f.Points {
		// 恢复也要守住当前版本的边界：过期/未来分钟、负数耗时、错误数超过请求数都视为脏点。
		if p.Minute < cutoff || p.Minute > nowMinute ||
			p.Requests <= 0 || p.Errors < 0 || p.Errors > p.Requests ||
			p.DurationSumMs < 0 || p.MaxDurationMs < 0 {
			continue
		}
		r.series[p.Minute] = &seriesAcc{
			requests:      p.Requests,
			errors:        p.Errors,
			durationSumMs: p.DurationSumMs,
			maxDurationMs: p.MaxDurationMs,
		}
		if p.Minute > r.lastSeriesMinute {
			r.lastSeriesMinute = p.Minute
		}
	}
}

// persistSeries 原子写入近 24 小时的分钟时序。调用方不得持有 r.mu。
func (r *Recorder) persistSeries() {
	if r == nil || r.seriesPath == "" {
		return
	}
	r.persistMu.Lock()
	defer r.persistMu.Unlock()

	r.mu.Lock()
	nowMinute := r.nowTime().Unix() / 60
	cutoff := nowMinute - seriesRetentionMinutes + 1
	points := make([]seriesDiskPoint, 0, len(r.series))
	for m, acc := range r.series {
		if m < cutoff {
			continue
		}
		points = append(points, seriesDiskPoint{
			Minute:        m,
			Requests:      acc.requests,
			Errors:        acc.errors,
			DurationSumMs: acc.durationSumMs,
			MaxDurationMs: acc.maxDurationMs,
		})
	}
	r.mu.Unlock()
	sort.Slice(points, func(i, j int) bool { return points[i].Minute < points[j].Minute })
	raw, err := json.Marshal(seriesFile{Version: seriesVersion, Points: points})
	if err != nil {
		log.Printf("[reqlog] 序列化时序失败: %v", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(r.seriesPath), 0o700); err != nil {
		log.Printf("[reqlog] 创建时序目录失败: %v", err)
		return
	}
	tmp := r.seriesPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("[reqlog] 写时序临时文件失败: %v", err)
		return
	}
	if err := os.Rename(tmp, r.seriesPath); err != nil {
		log.Printf("[reqlog] 替换时序文件失败: %v", err)
	}
}

// Series 返回最近 minutes 分钟的分钟级聚合（升序，上限 24h）。
// 不依赖 Snapshot 的固定 60 分钟窗口，供脚本/前端按需取更长曲线。
func (r *Recorder) Series(minutes int) []SeriesPoint {
	if r == nil {
		return []SeriesPoint{}
	}
	if minutes <= 0 {
		minutes = seriesSnapshotMinutes
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seriesPointsLocked(r.nowTime().Unix()/60, minutes)
}

type archiveWriter struct {
	cfg       Config
	ch        chan Event
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	dropped   atomic.Uint64
	lastErrMu sync.Mutex
	lastErr   string

	file *os.File
	buf  *bufio.Writer
	path string
	day  string
	size int64
}

func newArchiveWriter(cfg Config) *archiveWriter {
	if !cfg.Enabled || strings.TrimSpace(cfg.Dir) == "" {
		return &archiveWriter{cfg: cfg}
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 7
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 100 << 20
	}
	if cfg.FileMaxBytes <= 0 {
		cfg.FileMaxBytes = defaultFileMax
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueue
	}
	w := &archiveWriter{
		cfg:  cfg,
		ch:   make(chan Event, cfg.QueueSize),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		w.setErr(err)
		w.cfg.Enabled = false
		close(w.done)
		return w
	}
	go w.run()
	return w
}

func (w *archiveWriter) enabled() bool {
	return w != nil && w.cfg.Enabled && w.cfg.Dir != "" && w.done != nil
}

func (w *archiveWriter) enqueue(e Event) {
	if !w.enabled() {
		return
	}
	select {
	case w.ch <- e:
	default:
		w.dropped.Add(1)
	}
}

func (w *archiveWriter) run() {
	defer close(w.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case e := <-w.ch:
			w.writeEvent(e)
		case <-ticker.C:
			w.flush()
			w.prune()
		case <-w.stop:
			for {
				select {
				case e := <-w.ch:
					w.writeEvent(e)
				default:
					w.flush()
					w.closeFile()
					return
				}
			}
		}
	}
}

func (w *archiveWriter) writeEvent(e Event) {
	raw, err := json.Marshal(e)
	if err != nil {
		w.setErr(err)
		return
	}
	now := e.Time
	if now.IsZero() {
		now = time.Now()
	}
	day := now.Format("2006-01-02")
	if w.file == nil || w.day != day {
		if err := w.openFile(now, false); err != nil {
			w.setErr(err)
			return
		}
	}
	if w.size > 0 && w.size+int64(len(raw))+1 > w.cfg.FileMaxBytes {
		if err := w.openFile(now, true); err != nil {
			w.setErr(err)
			return
		}
	}
	if _, err := w.buf.Write(raw); err != nil {
		w.setErr(err)
		return
	}
	if err := w.buf.WriteByte('\n'); err != nil {
		w.setErr(err)
		return
	}
	w.size += int64(len(raw)) + 1
}

func (w *archiveWriter) openFile(now time.Time, rotate bool) error {
	w.closeFile()
	day := now.Format("2006-01-02")
	if err := os.MkdirAll(w.cfg.Dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(w.cfg.Dir, "requests-"+day+".jsonl")
	if rotate {
		path = nextArchivePath(w.cfg.Dir, day)
	} else if latest := latestArchiveForDay(w.cfg.Dir, day); latest != "" {
		path = filepath.Join(w.cfg.Dir, latest)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.file = f
	w.buf = bufio.NewWriterSize(f, 64<<10)
	w.path = path
	w.day = day
	w.size = info.Size()
	return nil
}

func latestArchiveForDay(dir, day string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	prefix := "requests-" + day
	best := ""
	bestIndex := -1
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		idx := 0
		if name[len(prefix):len(name)-len(".jsonl")] != "" {
			part := strings.TrimSuffix(strings.TrimPrefix(name[len(prefix):], "."), ".jsonl")
			n, err := strconv.Atoi(part)
			if err != nil {
				continue
			}
			idx = n
		}
		if idx > bestIndex {
			bestIndex = idx
			best = name
		}
	}
	if best == "" {
		return ""
	}
	return best
}

func nextArchivePath(dir, day string) string {
	base := filepath.Join(dir, "requests-"+day)
	path := base + ".jsonl"
	for i := 1; fileExists(path); i++ {
		path = fmt.Sprintf("%s.%d.jsonl", base, i)
	}
	return path
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func (w *archiveWriter) flush() {
	if w.buf == nil {
		return
	}
	if err := w.buf.Flush(); err != nil {
		w.setErr(err)
	}
}

func (w *archiveWriter) closeFile() {
	if w.buf != nil {
		_ = w.buf.Flush()
	}
	if w.file != nil {
		_ = w.file.Close()
	}
	w.file = nil
	w.buf = nil
	w.path = ""
	w.day = ""
	w.size = 0
}

func (w *archiveWriter) prune() {
	if !w.enabled() {
		return
	}
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		w.setErr(err)
		return
	}
	type item struct {
		path  string
		size  int64
		mtime time.Time
	}
	items := make([]item, 0, len(entries))
	var total int64
	cutoff := time.Now().AddDate(0, 0, -w.cfg.RetentionDays)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "requests-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(w.cfg.Dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, item{path: path, size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].mtime.Equal(items[j].mtime) {
			return items[i].path < items[j].path
		}
		return items[i].mtime.Before(items[j].mtime)
	})
	for _, it := range items {
		if it.path != w.path && (it.mtime.Before(cutoff) || total > w.cfg.MaxBytes) {
			if err := os.Remove(it.path); err == nil {
				total -= it.size
			}
		}
	}
}

func (w *archiveWriter) read(limit int, filter Filter) ([]Event, error) {
	if !w.enabled() {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > defaultReadMax {
		limit = defaultReadMax
	}
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		return nil, err
	}
	// 文件读取顺序无关紧要：结果一律按事件时间排序。不能依赖归档文件的 mtime 还原时间
	// 顺序——同一秒内连续轮转写出的多个文件 mtime 经常完全相同（Linux 文件时间戳粒度粗），
	// os.ReadDir 的字典序又会把装着最早事件的基准文件 requests-<day>.jsonl 排在
	// requests-<day>.N.jsonl 之后；目录被整体拷贝 / 恢复备份后 mtime 更不可信。
	// 按「日期分组、从新到旧、文件内从尾往前」读，凑够 limit 就停。
	//
	// 以前是：把 retention 期内**所有**归档文件整读 + 每条 JSON 都反序列化 +
	// 全量排序后再截断。7 天 retention + 正常流量下就是几十万条记录，一次请求
	// 10s 起步（面板「请求日志」实测 600 条要 10.6s）。而这个接口要的只是
	// "最近 N 条"，完全没必要碰老数据：
	//   - 文件名带日期（requests-YYYY-MM-DD.jsonl[.N]），日期序可靠；
	//   - 同一天内后缀越大越新；
	//   - 文件内按写入顺序追加，所以从文件尾往前扫就是时间倒序。
	// 停止条件：某一天读完后已凑够 limit —— 更早的日期不可能包含更新的记录。
	var out []Event
	for _, day := range archiveDaysDesc(entries) {
		for _, name := range day.filesDesc() {
			if len(out) >= limit {
				break
			}
			rows, err := readFileTail(filepath.Join(w.cfg.Dir, name), filter, limit-len(out))
			if err != nil {
				return out, err
			}
			out = append(out, rows...)
		}
		if len(out) >= limit {
			break
		}
	}
	// 契约：按事件时间倒序返回最近 limit 条（同一时刻用 Stable 保留落盘先后）。
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// archiveDay 某一天的全部归档文件（含轮转后缀）。
type archiveDay struct {
	day   string
	files []archiveFile // 已排序：后缀大的（新的）在前
}

type archiveFile struct {
	name string
	seq  int // 后缀数字；无后缀 = 0（当天最早的那个文件）
}

func (d archiveDay) filesDesc() []string {
	out := make([]string, 0, len(d.files))
	for _, f := range d.files {
		out = append(out, f.name)
	}
	return out
}

// archiveDaysDesc 把归档文件按日期分组，返回日期从新到旧的组。
//
// 文件名格式：requests-YYYY-MM-DD.jsonl（当天基准文件）与
// requests-YYYY-MM-DD.N.jsonl（大小轮转）。日期部分可直接字典序比较。
func archiveDaysDesc(entries []os.DirEntry) []archiveDay {
	byDay := map[string]*archiveDay{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "requests-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(name, "requests-"), ".jsonl")
		day, seq := rest, 0
		if i := strings.LastIndex(rest, "."); i > 0 {
			day = rest[:i]
			if n, err := strconv.Atoi(rest[i+1:]); err == nil {
				seq = n
			}
		}
		g := byDay[day]
		if g == nil {
			g = &archiveDay{day: day}
			byDay[day] = g
		}
		g.files = append(g.files, archiveFile{name: name, seq: seq})
	}
	days := make([]archiveDay, 0, len(byDay))
	for _, g := range byDay {
		sort.Slice(g.files, func(i, j int) bool { return g.files[i].seq > g.files[j].seq })
		days = append(days, *g)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].day > days[j].day })
	return days
}

// archiveTailChunk 反向扫描的分块大小（测试可覆盖以强制跨块边界）。
var archiveTailChunk int64 = 256 << 10

// readFileTail 从文件尾向前分块扫描，凑够 need 条匹配就停（不必读完整个文件）。
//
// 为什么反向读：日志只有追加，越靠文件尾越新；找"最近 N 条"从尾往前扫命中率最高，
// 大文件下能把读取量从"整个文件"降到"最后几十 KB"。
//
// 跨块处理：块边界会切开某一行——被切开的那行，前半在本次块尾、后半在上一次读到
// （更新）的块里。所以用 tailPartial（本块尾部半行）+ carry（上一块的续接部分）
// 拼回完整行再解析；拼不上的整块并入 carry 继续往前。丢了这一步就会零星丢记录。
func readFileTail(path string, filter Filter, need int) ([]Event, error) {
	if need <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	var (
		out    []Event
		carry  []byte // 上一块（更新侧）留下的半行续接部分
		offset = size
	)
	for offset > 0 && len(out) < need {
		n := archiveTailChunk
		if offset < n {
			n = offset
		}
		offset -= n
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, offset); err != nil && err != io.EOF {
			return out, err
		}
		data := buf
		var tailPartial []byte
		// 本块尾部（较新一侧）被切开：摘出来等和 carry 拼。
		if offset+n < size {
			if j := lastIndexByte(data, '\n'); j >= 0 {
				tailPartial = data[j+1:]
				data = data[:j+1]
			} else {
				tailPartial = data
				data = nil
			}
		}
		// 先处理"跨块那一行"（它是本块里最新的一行）。
		if len(carry) > 0 {
			if tailPartial != nil {
				line := make([]byte, 0, len(tailPartial)+len(carry))
				line = append(line, tailPartial...)
				line = append(line, carry...)
				appendEvent(&out, line, filter)
			}
			carry = nil
		}
		// 本块头部（较旧一侧）也可能是半行：留到下一块（更旧）拼。
		if offset > 0 {
			if i := indexByte(data, '\n'); i >= 0 {
				carry = append([]byte{}, data[:i+1]...)
				data = data[i+1:]
			} else {
				carry = append([]byte{}, data...)
				continue
			}
		}
		// 本块剩下的都是完整行：从后往前解析（= 时间倒序）。
		lines := splitLines(data)
		for i := len(lines) - 1; i >= 0 && len(out) < need; i-- {
			if len(lines[i]) == 0 {
				continue
			}
			appendEvent(&out, lines[i], filter)
		}
	}
	return out, nil
}

func appendEvent(out *[]Event, line []byte, filter Filter) {
	if len(line) == 0 {
		return
	}
	var e Event
	if json.Unmarshal(line, &e) != nil || !filter.match(e) {
		return
	}
	*out = append(*out, e)
}

func lastIndexByte(b []byte, c byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

// splitLines 按 '\n' 切分，保留每行原始字节（不拷贝整行，只切片）。
func splitLines(b []byte) [][]byte {
	out := make([][]byte, 0, 64)
	start := 0
	for i := range b {
		if b[i] == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

func readFile(path string, filter Filter) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var out []Event
	for scanner.Scan() {
		var e Event
		if json.Unmarshal(scanner.Bytes(), &e) != nil || !filter.match(e) {
			continue
		}
		out = append(out, e)
	}
	return out, scanner.Err()
}

func (f Filter) match(e Event) bool {
	if f.Outcome != "" && e.Outcome != f.Outcome {
		return false
	}
	if !containsFold(e.Account, f.Account) {
		return false
	}
	if !containsFold(e.Model, f.Model) {
		return false
	}
	if !containsFold(e.ClientIP, f.ClientIP) {
		return false
	}
	if !containsFold(e.UserAgent, f.UserAgent) {
		return false
	}
	if !f.From.IsZero() && e.Time.Before(f.From) {
		return false
	}
	if !f.To.IsZero() && e.Time.After(f.To) {
		return false
	}
	return true
}

// containsFold 大小写不敏感的子串匹配；needle 为空视为命中（不筛该字段）。
func containsFold(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func (w *archiveWriter) stats() ArchiveStats {
	s := ArchiveStats{Enabled: w.enabled(), Dir: w.cfg.Dir, DroppedWrites: w.dropped.Load(), LastError: w.errString()}
	if !s.Enabled {
		return s
	}
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		s.LastError = err.Error()
		return s
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "requests-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		if info, err := entry.Info(); err == nil {
			s.Files++
			s.Bytes += info.Size()
		}
	}
	return s
}

func (w *archiveWriter) close() {
	if !w.enabled() {
		return
	}
	w.closeOnce.Do(func() {
		close(w.stop)
		<-w.done
	})
}

func (w *archiveWriter) setErr(err error) {
	if err == nil {
		return
	}
	w.lastErrMu.Lock()
	w.lastErr = err.Error()
	w.lastErrMu.Unlock()
}

func (w *archiveWriter) errString() string {
	w.lastErrMu.Lock()
	defer w.lastErrMu.Unlock()
	return w.lastErr
}

// ArchiveDir 返回归档目录（未启用归档时返回空串）。
//
// 给面板「下载当日归档」用：面板只持有 Recorder，不该自己猜目录结构
// （文件命名 requests-YYYY-MM-DD.jsonl 属于 reqlog 的实现细节）。
func (r *Recorder) ArchiveDir() string {
	if r == nil || r.archive == nil || !r.archive.enabled() {
		return ""
	}
	return r.archive.cfg.Dir
}
