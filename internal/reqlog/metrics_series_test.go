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

func TestMinuteSeriesAggregation(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.Local)
	now := base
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
	r1.now = func() time.Time { return base }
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

func TestSeriesPersistOnMinuteRollover(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Truncate(time.Minute)
	cfg := Config{Enabled: true, Dir: dir, RetentionDays: 7, MaxBytes: 1 << 20, FileMaxBytes: 1 << 20}
	now := base
	r := New(cfg)
	t.Cleanup(r.Close)
	r.now = func() time.Time { return now }

	r.Record(Event{Time: base, OK: true, Status: 200, DurationMs: 10})
	r.Record(Event{Time: base.Add(time.Minute), OK: true, Status: 200, DurationMs: 20})

	raw, err := os.ReadFile(filepath.Join(dir, seriesFileName))
	if err != nil {
		t.Fatalf("换分钟未触发落盘: %v", err)
	}
	var f seriesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("时序文件非法 JSON: %v", err)
	}
	if len(f.Points) != 2 || f.Points[0].Minute != base.Unix()/60 || f.Points[1].Minute != base.Add(time.Minute).Unix()/60 {
		t.Fatalf("换分钟落盘点 = %+v", f.Points)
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
