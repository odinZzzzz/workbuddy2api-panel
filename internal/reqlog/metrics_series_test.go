package reqlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestQPSWindowsAndPeak(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.Local)
	now := base
	r := New(Config{})
	r.now = func() time.Time { return now }

	for i := 0; i < 15; i++ {
		r.Record(Event{Time: now, OK: true, Status: 200, DurationMs: 10})
	}
	s := r.Snapshot()
	if s.QPS != 1.5 || s.QPS1m != 0.25 || s.QPSPeak != 15 {
		t.Fatalf("初始 QPS = %v / 1m=%v / peak=%v, want 1.5 / 0.25 / 15", s.QPS, s.QPS1m, s.QPSPeak)
	}

	now = base.Add(5 * time.Second)
	r.Record(Event{Time: now, OK: false, Status: 500, DurationMs: 30})
	s = r.Snapshot()
	if s.QPS != 1.6 || s.QPS1m != 0.27 || s.QPSPeak != 15 {
		t.Fatalf("+5s QPS = %v / 1m=%v / peak=%v, want 1.6 / 0.27 / 15", s.QPS, s.QPS1m, s.QPSPeak)
	}

	// 11 秒后：base 那一秒滑出 10 秒短窗，只剩 +5s 的 1 条。
	now = base.Add(11 * time.Second)
	s = r.Snapshot()
	if s.QPS != 0.1 {
		t.Fatalf("+11s 短窗 QPS = %v, want 0.1", s.QPS)
	}

	// 超过 60 秒后两个窗口都应回落到 0，但峰值保留。
	now = base.Add(66 * time.Second)
	s = r.Snapshot()
	if s.QPS != 0 || s.QPS1m != 0 || s.QPSPeak != 15 {
		t.Fatalf("+66s QPS = %v / 1m=%v / peak=%v, want 0 / 0 / 15", s.QPS, s.QPS1m, s.QPSPeak)
	}
}

// 同秒完成、乱序开始：跨日长请求不能把完成量记回昨天，也不能改写归档时间。
func TestCompletionMetricsPreserveArchiveStart(t *testing.T) {
	now := time.Date(2026, 12, 31, 0, 0, 5, 500_000_000, time.Local)
	start := now.Add(-70 * time.Second)
	dir := t.TempDir()
	r := New(Config{Enabled: true, Dir: dir})
	r.now = func() time.Time { return now }
	r.Record(Event{RequestID: "short", Time: now.Add(-100 * time.Millisecond), OK: true, Status: 200, DurationMs: 100})
	r.Record(Event{RequestID: "stream", Time: start, Status: 200, Outcome: OutcomeStreamError, DurationMs: 70_000})
	r.Close()

	s := r.Snapshot()
	if s.QPS != 0.2 || s.QPS1m != 0.03 || s.QPSPeak != 2 {
		t.Errorf("同秒完成两条：qps=%v qps_1m=%v peak=%v", s.QPS, s.QPS1m, s.QPSPeak)
	}
	want := SeriesPoint{T: "2026-12-31T00:00", Requests: 2, Errors: 1, ErrorRate: 50, AvgDurationMs: 35_050, MaxDurationMs: 70_000}
	if len(s.Series) != 1 || s.Series[0] != want {
		t.Errorf("完成分钟 = %+v, want %+v", s.Series, want)
	}
	if len(s.Recent) != 2 || !s.Recent[0].Time.Equal(start) {
		t.Errorf("最近记录未保留长请求开始时间：%+v", s.Recent)
	}
	rows, err := r.ReadArchive(2, Filter{From: start, To: start})
	if err != nil || len(rows) != 1 || rows[0].RequestID != "stream" || !rows[0].Time.Equal(start) {
		t.Fatalf("按开始时间筛选归档：rows=%+v err=%v", rows, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "requests-2026-12-30.jsonl")); err != nil {
		t.Errorf("跨日请求未归档到开始日期：%v", err)
	}
}

func TestCompletionMetricsRingCollision(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 1, 0, 0, time.Local)
	r := New(Config{})
	r.now = func() time.Time { return now }
	r.Record(Event{Time: now, OK: true})
	// 旧开始时间与当前秒在 60 槽环形数组中同位，不能清零刚写入的计数。
	r.Record(Event{Time: now.Add(-time.Minute), OK: true, DurationMs: 60_000})
	if s := r.Snapshot(); s.QPS != 0.2 || s.QPS1m != 0.03 || s.QPSPeak != 2 {
		t.Fatalf("秒桶被覆盖：qps=%v qps_1m=%v peak=%v", s.QPS, s.QPS1m, s.QPSPeak)
	}
	now = now.Add(60 * time.Second)
	r.Record(Event{OK: true})
	if s := r.Snapshot(); s.QPS != 0.1 || s.QPS1m != 0.02 || s.QPSPeak != 2 || !s.Recent[0].Time.Equal(now) {
		t.Fatalf("秒桶轮转或空时间回填错误：%+v", s)
	}
}

func TestCompletionSeriesRetentionBoundary(t *testing.T) {
	base := time.Date(2026, 12, 30, 9, 0, 0, 0, time.Local)
	now := base
	r := New(Config{})
	r.now = func() time.Time { return now }
	r.Record(Event{OK: true})
	now = base.Add(time.Minute)
	r.Record(Event{OK: true})
	now = base.Add(24 * time.Hour)
	// 在保留窗口外开始，恰好在窗口滚动时完成。
	r.Record(Event{Time: base, OK: true, DurationMs: (24 * time.Hour).Milliseconds()})
	pts := r.Series(SeriesMaxMinutes)
	if len(pts) != 2 || pts[0].T != "2026-12-30T09:01" || pts[1].T != "2026-12-31T09:00" {
		t.Fatalf("24 小时窗口边界错误：%+v", pts)
	}
	if _, stale := r.series[base.Unix()/60]; stale {
		t.Fatal("过期分钟仍占用内存")
	}
}

func TestMinuteSeriesAggregation(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.Local)
	now := base.Add(10 * time.Second)
	r := New(Config{})
	r.now = func() time.Time { return now }

	r.Record(Event{Time: base.Add(5 * time.Second), OK: true, Status: 200, DurationMs: 100})
	r.Record(Event{Time: base.Add(8 * time.Second), OK: false, Status: 500, DurationMs: 300})
	s := r.Snapshot()
	if len(s.Series) != 1 {
		t.Fatalf("Series len = %d, want 1", len(s.Series))
	}
	p := s.Series[0]
	if p.T != "2026-12-29T09:00" || p.Requests != 2 || p.Errors != 1 ||
		p.ErrorRate != 50 || p.AvgDurationMs != 200 || p.MaxDurationMs != 300 {
		t.Fatalf("分钟点 = %+v", p)
	}

	now = base.Add(time.Minute + 10*time.Second)
	r.Record(Event{Time: now, OK: true, Status: 200, DurationMs: 50})
	s = r.Snapshot()
	if len(s.Series) != 2 {
		t.Fatalf("跨分钟后 Series len = %d, want 2", len(s.Series))
	}
	last := s.Series[1]
	if last.T != "2026-12-29T09:01" || last.Requests != 1 || last.Errors != 0 ||
		last.ErrorRate != 0 || last.AvgDurationMs != 50 || last.MaxDurationMs != 50 {
		t.Fatalf("下一分钟点 = %+v", last)
	}
	one := r.Series(1)
	if len(one) != 1 || one[0].T != "2026-12-29T09:01" {
		t.Fatalf("Series(1) = %+v", one)
	}
	if got := r.Series(0); len(got) != 2 {
		t.Fatalf("Series(0) 默认 60 分钟应含 2 个点: %+v", got)
	}
	var nilRec *Recorder
	if got := nilRec.Series(5); len(got) != 0 {
		t.Fatalf("nil Recorder Series = %+v", got)
	}
}

func TestSeriesPersistenceAndReload(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Truncate(time.Minute)
	cfg := Config{Enabled: true, Dir: dir, RetentionDays: 7, MaxBytes: 1 << 20, FileMaxBytes: 1 << 20}

	r1 := New(cfg)
	r1.now = func() time.Time { return base.Add(4 * time.Second) }
	r1.Record(Event{Time: base.Add(2 * time.Second), OK: true, Status: 200, DurationMs: 100})
	r1.Record(Event{Time: base.Add(3 * time.Second), OK: false, Status: 502, DurationMs: 400})
	r1.Close()

	raw, err := os.ReadFile(filepath.Join(dir, seriesFileName))
	if err != nil {
		t.Fatalf("时序文件未写出: %v", err)
	}
	var f seriesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("时序文件非法 JSON: %v", err)
	}
	if len(f.Points) != 1 || f.Points[0].Requests != 2 || f.Points[0].Errors != 1 || f.Points[0].DurationSumMs != 500 {
		t.Fatalf("落盘点 = %+v", f.Points)
	}

	r2 := New(cfg)
	t.Cleanup(r2.Close)
	r2.now = func() time.Time { return base }
	got := r2.Snapshot().Series
	if len(got) != 1 {
		t.Fatalf("重启恢复 Series len = %d, want 1", len(got))
	}
	if got[0].Requests != 2 || got[0].Errors != 1 || got[0].AvgDurationMs != 250 || got[0].MaxDurationMs != 400 {
		t.Fatalf("恢复点 = %+v", got[0])
	}
}

func waitSeriesFilePoints(t *testing.T, path string, want int) seriesFile {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		raw, err := os.ReadFile(path)
		if err == nil {
			var f seriesFile
			if json.Unmarshal(raw, &f) == nil && len(f.Points) == want {
				return f
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待时序落盘 %d 点超时: %v", want, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSeriesPersistOnMinuteRollover(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Truncate(time.Minute)
	cfg := Config{Enabled: true, Dir: dir, RetentionDays: 7, MaxBytes: 1 << 20, FileMaxBytes: 1 << 20}
	now := base
	r := New(cfg)
	t.Cleanup(r.Close)
	r.now = func() time.Time { return now }

	r.Record(Event{Time: base, OK: true, Status: 200, DurationMs: 10})
	r.mu.Lock()
	now = base.Add(time.Minute)
	r.mu.Unlock()
	r.Record(Event{Time: now.Add(-20 * time.Millisecond), OK: true, Status: 200, DurationMs: 20})

	f := waitSeriesFilePoints(t, filepath.Join(dir, seriesFileName), 2)
	if len(f.Points) != 2 || f.Points[0].Minute != base.Unix()/60 || f.Points[1].Minute != base.Add(time.Minute).Unix()/60 {
		t.Fatalf("换分钟落盘点 = %+v", f.Points)
	}
}

func TestSeriesPersistenceDoesNotBlockRecord(t *testing.T) {
	dir := t.TempDir()
	// 用两分钟前作为基准，保证 base+1 分钟在真实时间下也不是未来分钟（loadSeries 会拒绝未来点）。
	base := time.Now().Add(-2 * time.Minute).Truncate(time.Minute)
	r := New(Config{Enabled: true, Dir: dir, RetentionDays: 7, MaxBytes: 1 << 20, FileMaxBytes: 1 << 20})
	t.Cleanup(r.Close)
	r.now = func() time.Time { return base }

	r.persistMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			r.persistMu.Unlock()
			locked = false
		}
	}
	defer unlock()

	start := time.Now()
	r.Record(Event{OK: true, Status: 200, DurationMs: 5})
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("首条 Record 被写盘阻塞: %v", elapsed)
	}
	r.mu.Lock()
	r.now = func() time.Time { return base.Add(time.Minute) }
	r.mu.Unlock()
	r.Record(Event{Time: base.Add(time.Minute), OK: true, Status: 200, DurationMs: 6})
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("跨分钟 Record 被写盘阻塞: %v", elapsed)
	}
	unlock()

	f := waitSeriesFilePoints(t, filepath.Join(dir, seriesFileName), 2)
	if f.Points[0].Requests != 1 || f.Points[1].Requests != 1 {
		t.Fatalf("合并快照落盘 = %+v", f.Points)
	}
	r.Close()
	r2 := New(Config{Enabled: true, Dir: dir})
	t.Cleanup(r2.Close)
	r2.now = func() time.Time { return base.Add(time.Minute) }
	if got := r2.Snapshot().Series; len(got) != 2 {
		t.Fatalf("重启恢复 = %+v", got)
	}
}

// 损坏的时序文件不应影响指标主路径，启动时忽略即可。
func TestSeriesLoadCorruptFileIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, seriesFileName), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Config{Enabled: true, Dir: dir})
	t.Cleanup(r.Close)
	if got := r.Snapshot().Series; len(got) != 0 {
		t.Fatalf("损坏文件不应载入序列: %+v", got)
	}
	r.Record(Event{OK: true, Status: 200, DurationMs: 5})
	if len(r.Snapshot().Series) != 1 {
		t.Fatalf("损坏文件后应继续正常聚合")
	}
}

func TestSeriesLoadRejectsInvalidPoints(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Truncate(time.Minute)
	nowMinute := base.Unix() / 60
	points := []seriesDiskPoint{
		{Minute: nowMinute, Requests: 2, Errors: 1, DurationSumMs: 500, MaxDurationMs: 400},
		{Minute: nowMinute + 1, Requests: 1, DurationSumMs: 10},
		{Minute: nowMinute - 1, Requests: 1, Errors: 2, DurationSumMs: 10},
		{Minute: nowMinute - 2, Requests: 1, DurationSumMs: -1},
		{Minute: nowMinute - 3, Requests: 1, DurationSumMs: 10, MaxDurationMs: -5},
		{Minute: nowMinute - 1450, Requests: 1, DurationSumMs: 10},
	}
	raw, err := json.Marshal(seriesFile{Version: seriesVersion, Points: points})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, seriesFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Config{Enabled: true, Dir: dir})
	t.Cleanup(r.Close)
	r.now = func() time.Time { return base }
	got := r.Snapshot().Series
	if len(got) != 1 || got[0].T != base.Format("2006-01-02T15:04") ||
		got[0].Requests != 2 || got[0].Errors != 1 || got[0].AvgDurationMs != 250 {
		t.Fatalf("恢复后应只剩 1 个合法点: %+v", got)
	}
	if len(r.series) != 1 || len(r.Snapshot().Series) != 1 {
		t.Fatalf("脏点未过滤: inMemory=%d snapshot=%d", len(r.series), len(r.Snapshot().Series))
	}

	later := base.Add(time.Minute)
	r.now = func() time.Time { return later }
	r.Record(Event{OK: true, Status: 200, DurationMs: 10})
	r.Close()
	raw, err = os.ReadFile(filepath.Join(dir, seriesFileName))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk seriesFile
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if len(onDisk.Points) != 2 || onDisk.Points[0].Minute != nowMinute || onDisk.Points[1].Minute != nowMinute+1 {
		t.Fatalf("脏点不应被写回: %+v", onDisk.Points)
	}
}

func TestSeriesLoadUnknownVersionRejected(t *testing.T) {
	dir := t.TempDir()
	write := seriesFile{Version: seriesVersion + 1, Points: []seriesDiskPoint{{Minute: time.Now().Unix() / 60, Requests: 1, DurationSumMs: 1}}}
	raw, err := json.Marshal(write)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, seriesFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Config{Enabled: true, Dir: dir})
	t.Cleanup(r.Close)
	if len(r.series) != 0 || len(r.Snapshot().Series) != 0 {
		t.Fatalf("未知版本不应载入: %+v", r.series)
	}
}

func TestSeriesLoadCapsMemoryToRetentionWindow(t *testing.T) {
	dir := t.TempDir()
	nowMinute := time.Now().Unix() / 60
	points := make([]seriesDiskPoint, 2000)
	for i := range points {
		points[i] = seriesDiskPoint{Minute: nowMinute - int64(i), Requests: 1, DurationSumMs: 1}
	}
	raw, err := json.Marshal(seriesFile{Version: seriesVersion, Points: points})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, seriesFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Config{Enabled: true, Dir: dir})
	t.Cleanup(r.Close)
	if len(r.series) != seriesRetentionMinutes {
		t.Fatalf("内存点数=%d，want %d", len(r.series), seriesRetentionMinutes)
	}
	for m := range r.series {
		if m < nowMinute-seriesRetentionMinutes+1 || m > nowMinute {
			t.Fatalf("越界分钟被保留: %d (now=%d)", m, nowMinute)
		}
	}
}

func TestMetricsConcurrentAccess(t *testing.T) {
	r := New(Config{Enabled: true, Dir: t.TempDir()})
	t.Cleanup(r.Close)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				r.Begin()
				r.Record(Event{OK: i%2 == 0, Status: 200, DurationMs: int64(i)})
				if i%10 == 0 {
					_ = r.Snapshot()
					_ = r.Series(60)
				}
			}
		}()
	}
	wg.Wait()
	s := r.Snapshot()
	if s.Completed != 800 || s.Series == nil {
		t.Fatalf("并发后 completed=%d series=%v", s.Completed, s.Series)
	}
}
