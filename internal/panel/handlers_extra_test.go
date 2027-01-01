package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/balancehist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
)

func TestEtagMatch(t *testing.T) {
	cases := []struct {
		header, etag string
		want         bool
	}{
		{`"abc"`, `"abc"`, true},
		{`W/"abc"`, `"abc"`, true},
		{`"x", "abc"`, `"abc"`, true},
		{`*`, `"abc"`, true},
		{`"zzz"`, `"abc"`, false},
		{``, `"abc"`, false},
	}
	for _, c := range cases {
		if got := etagMatch(c.header, c.etag); got != c.want {
			t.Errorf("etagMatch(%q,%q)=%v want %v", c.header, c.etag, got, c.want)
		}
	}
}

func TestStylesheetAndEChartsCache(t *testing.T) {
	p := New(Config{Version: "test"})
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"css": p.styleSheet, "echarts": p.echartsScript,
	} {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d", name, rec.Code)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Errorf("%s: 缺 ETag", name)
		}
		req2 := httptest.NewRequest(http.MethodGet, "/x", nil)
		req2.Header.Set("If-None-Match", etag)
		rec2 := httptest.NewRecorder()
		h(rec2, req2)
		if rec2.Code != http.StatusNotModified {
			t.Errorf("%s: If-None-Match 应 304，got %d", name, rec2.Code)
		}
	}
}

func TestRequestLogsDaysAndDownload(t *testing.T) {
	// 未接线：days enabled=false；download 501
	p := New(Config{Version: "test"})
	rec := httptest.NewRecorder()
	p.requestLogsDays(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/days", nil))
	if rec.Code != http.StatusOK || decodeBody(t, rec)["enabled"] != false {
		t.Errorf("nil recorder days: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	p.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("nil recorder download 应 501，got %d", rec.Code)
	}

	dir := t.TempDir()
	rl := reqlog.New(reqlog.Config{Dir: dir, Enabled: true, RetentionDays: 1, QueueSize: 16})
	t.Cleanup(rl.Close)
	for _, name := range []string{"requests-2026-12-01.jsonl", "requests-2026-12-02.jsonl", "random.txt", "requests-bad.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{\"x\":1}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p2 := New(Config{Version: "test", RequestLog: rl})

	rec = httptest.NewRecorder()
	p2.requestLogsDays(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/days", nil))
	m := decodeBody(t, rec)
	if m["enabled"] != true {
		t.Fatalf("days enabled: %v", m)
	}
	days, _ := m["days"].([]any)
	if len(days) != 2 || days[0] != "2026-12-01" || days[1] != "2026-12-02" {
		t.Errorf("days=%v", m["days"])
	}

	// 非法 day → 400
	rec = httptest.NewRecorder()
	p2.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download?day=../../etc/passwd", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("非法 day 应 400，got %d", rec.Code)
	}
	// 缺失日期 → 404 且列出可用日期
	rec = httptest.NewRecorder()
	p2.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download?day=2026-12-09", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("缺失日期应 404，got %d", rec.Code)
	}
	body := rec.Body.String()
	if !containsAll(body, "2026-12-01", "2026-12-02") {
		t.Errorf("404 应列出可用日期: %s", body)
	}
	// 正常下载
	rec = httptest.NewRecorder()
	p2.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download?day=2026-12-01", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("下载应 200，got %d", rec.Code)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd == "" {
		t.Error("缺 Content-Disposition")
	}
	if ct := rec.Header().Get("Content-Type"); ct == "" || ct[:20] != "application/x-ndjson" {
		t.Errorf("Content-Type=%q", ct)
	}
	if rec.Body.String() != "{\"x\":1}\n" {
		t.Errorf("body=%q", rec.Body.String())
	}

	// 缺省 day = 今天
	today := time.Now().Format("2006-01-02")
	if err := os.WriteFile(filepath.Join(dir, "requests-"+today+".jsonl"), []byte("{\"today\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	p2.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download", nil))
	if rec.Code != http.StatusOK { // 若跨日恰好今天文件已存在则 200
		t.Errorf("缺省 day 应下载今天，got %d", rec.Code)
	}
}

func TestRequestLogsDownloadRotatedShards(t *testing.T) {
	dir := t.TempDir()
	rl := reqlog.New(reqlog.Config{Dir: dir, Enabled: true, RetentionDays: 7, QueueSize: 16})
	t.Cleanup(rl.Close)
	files := map[string]string{
		"requests-2026-12-03.jsonl":     "base\n",
		"requests-2026-12-03.1.jsonl":   "one\n",
		"requests-2026-12-03.2.jsonl":   "two\n",
		"requests-2026-12-03.10.jsonl":  "ten\n",
		"requests-2026-12-04.4.jsonl":   "only-four\n",
		"requests-2026-12-03.bad.jsonl": "bad\n",
		"requests-2026-12-03.5.tmp":     "ignored\n",
		"request-series.json":           "ignored\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := New(Config{Version: "test", RequestLog: rl})

	rec := httptest.NewRecorder()
	p.requestLogsDays(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/days", nil))
	m := decodeBody(t, rec)
	days, _ := m["days"].([]any)
	if len(days) != 2 || days[0] != "2026-12-03" || days[1] != "2026-12-04" {
		t.Fatalf("日期列表=%v，期望 12-03/12-04（分片去重、忽略非法名）", m["days"])
	}

	rec = httptest.NewRecorder()
	p.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download?day=2026-12-03", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("分片下载 yyyy 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Body.String(), "base\none\ntwo\nten\n"; got != want {
		t.Errorf("分片顺序/内容=%q want %q", got, want)
	}
	if strings.Contains(rec.Body.String(), "bad\n") || strings.Contains(rec.Body.String(), "only-four") {
		t.Errorf("混入了非法/异日内容: %q", rec.Body.String())
	}

	// 只剩轮转分片（没有基准文件）也应可下载。
	rec = httptest.NewRecorder()
	p.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download?day=2026-12-04", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "only-four\n" {
		t.Fatalf("仅分片下载=%d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	p.requestLogsDownload(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs/download?day=2026-12-05", nil))
	if rec.Code != http.StatusNotFound || !containsAll(rec.Body.String(), "2026-12-03", "2026-12-04") {
		t.Errorf("缺失日期提示=%d %s", rec.Code, rec.Body.String())
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestBalanceHistoryHandler(t *testing.T) {
	pl := newPoolWithAccounts("u1")
	p := New(Config{Version: "test", Pool: pl})
	rec := httptest.NewRecorder()
	p.balanceHistory(rec, httptest.NewRequest(http.MethodGet, "/panel/api/balance_history", nil))
	if rec.Code != http.StatusOK || decodeBody(t, rec)["enabled"] != false {
		t.Errorf("nil 应 enabled=false: %d %s", rec.Code, rec.Body.String())
	}

	bh, err := balancehist.Open(filepath.Join(t.TempDir(), "balance.jsonl"), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := bh.Append(map[string]int64{"u1": 100, "ghost": 50}); err != nil {
		t.Fatal(err)
	}
	p2 := New(Config{Version: "test", Pool: pl, BalanceHistory: bh})

	rec = httptest.NewRecorder()
	p2.balanceHistory(rec, httptest.NewRequest(http.MethodGet, "/panel/api/balance_history?hours=abc", nil))
	m := decodeBody(t, rec)
	if m["enabled"] != true || m["hours"].(float64) != 24 {
		t.Errorf("非法 hours 应默认 24: %v", m)
	}
	pts, _ := m["points"].([]any)
	if len(pts) != 1 {
		t.Fatalf("points=%v", m["points"])
	}
	pt := pts[0].(map[string]any)
	acc := pt["a"].(map[string]any)
	if len(acc) != 1 || acc["u1"].(float64) != 100 || pt["total"].(float64) != 100 {
		t.Errorf("应过滤掉不在池里的 ghost: %v", pt)
	}
	if m["accounts"].([]any)[0].(map[string]any)["uid"] != "u1" {
		t.Errorf("accounts=%v", m["accounts"])
	}

	rec = httptest.NewRecorder()
	p2.balanceHistory(rec, httptest.NewRequest(http.MethodGet, "/panel/api/balance_history?hours=999", nil))
	if h := decodeBody(t, rec)["hours"].(float64); h != 168 {
		t.Errorf("hours 应上限 168，got %v", h)
	}
	// 池为空时看不到任何账号 → 不输出点
	rec = httptest.NewRecorder()
	New(Config{Version: "test", Pool: pool.New(""), BalanceHistory: bh}).balanceHistory(rec, httptest.NewRequest(http.MethodGet, "/panel/api/balance_history", nil))
	if m := decodeBody(t, rec); len(m["points"].([]any)) != 0 {
		t.Errorf("空池应无 points: %v", m["points"])
	}
}

func TestLoginRegionsAndPollEarlyErrors(t *testing.T) {
	p := New(Config{Version: "test"})
	rec := httptest.NewRecorder()
	p.loginRegions(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/regions", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("loginRegions: %d", rec.Code)
	}
	regions, _ := decodeBody(t, rec)["regions"].([]any)
	if len(regions) == 0 {
		t.Error("regions 不应为空")
	}

	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("缺 state 应 400，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	p.loginPoll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/login/poll?state=nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("未知 state 应 404，got %d", rec.Code)
	}
}

func TestBatchTriggerHandlers(t *testing.T) {
	p := New(Config{Version: "test"})
	handlers := map[string]func(http.ResponseWriter, *http.Request){
		"checkinAll": p.checkinAll, "travelAll": p.travelAll, "activityAll": p.activityAll, "keepaliveAll": p.keepaliveAll,
	}
	for name, h := range handlers {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s nil scheduler 应 501，got %d", name, rec.Code)
		}
	}

	// 有 scheduler（空池）：触发成功并返回 started；后台 goroutine 在空池上是安全的
	sch := scheduler.New(scheduler.Config{Pool: pool.New("")})
	p2 := New(Config{Version: "test", Scheduler: sch})
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"checkinAll": p2.checkinAll, "travelAll": p2.travelAll, "activityAll": p2.activityAll, "keepaliveAll": p2.keepaliveAll,
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
		if rec.Code != http.StatusOK || decodeBody(t, rec)["started"] != true {
			t.Errorf("%s 应 200 started: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	time.Sleep(100 * time.Millisecond)
	_ = auth.Auth{}
}
