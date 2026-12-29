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
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

func newPoolWithAccounts(uids ...string) *pool.Pool {
	p := pool.New("")
	for _, uid := range uids {
		p.Add(&auth.Auth{UID: uid, Nickname: "nick-" + uid, AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	}
	return p
}

func callWithUID(h func(http.ResponseWriter, *http.Request), uid string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.SetPathValue("uid", uid)
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

// TestOverviewResponse 总览：池计数 + 元信息 + 降级/粘性/快照字段。
func TestOverviewResponse(t *testing.T) {
	pl := newPoolWithAccounts("u1", "u2")
	pl.Disable("u1", "test reason")
	pl.Pause("u2")
	until := time.Now().Add(time.Hour)
	p := New(Config{
		Version: "v-test", APIKey: "k", Pool: pl,
		StickyCount:   func() int { return 3 },
		DegradeStatus: func() (bool, time.Time) { return true, until },
		DegradeScopes: func() []map[string]any { return []map[string]any{{"realm": "cn", "seg": "abc"}} },
	})
	rec := httptest.NewRecorder()
	p.overview(rec, httptest.NewRequest(http.MethodGet, "/panel/api/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	checks := map[string]any{
		"version": "v-test", "auth_required": true, "sticky_sessions": float64(3),
		"total": float64(2), "disabled": float64(1), "paused": float64(1), "degrade_active": true,
	}
	for k, want := range checks {
		if m[k] != want {
			t.Errorf("%s=%v want %v", k, m[k], want)
		}
	}
	if m["credits_snapshot_at"] != nil {
		t.Errorf("零值快照应输出 null，got %v", m["credits_snapshot_at"])
	}
	if m["degrade_until"] == nil {
		t.Error("degrade_until 应有值")
	}
	if scopes, _ := m["degrade_scopes"].([]any); len(scopes) != 1 {
		t.Errorf("degrade_scopes=%v", m["degrade_scopes"])
	}
	if accts, _ := m["accounts"].([]any); len(accts) != 2 {
		t.Errorf("accounts len=%d", len(accts))
	}
}

// TestLogsHandlerReturnsRingEntries 日志接口返回环形缓冲里的条目。
func TestLogsHandlerReturnsRingEntries(t *testing.T) {
	p := New(Config{Version: "test"})
	_, _ = p.Logs().Write([]byte("2026-12-28 03:00:00 panel: hello-log-line\n"))
	rec := httptest.NewRecorder()
	p.logsHandler(rec, httptest.NewRequest(http.MethodGet, "/panel/api/logs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	m := decodeBody(t, rec)
	if entries, _ := m["entries"].([]any); len(entries) == 0 {
		t.Fatalf("logs 应含刚写入的条目: %v", m)
	}
	if !strings.Contains(rec.Body.String(), "hello-log-line") {
		t.Errorf("日志内容缺失: %s", rec.Body.String())
	}
}

// TestRequestMetricsNilAndWithRecorder 未接线 → 501；接线后返回快照。
func TestRequestMetricsNilAndWithRecorder(t *testing.T) {
	p := New(Config{Version: "test"})
	rec := httptest.NewRecorder()
	p.requestMetrics(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_metrics", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("nil recorder 应 501，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	p.requestSeries(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_series", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("requestSeries nil recorder 应 501，got %d", rec.Code)
	}

	rl := reqlog.New(reqlog.Config{Dir: t.TempDir(), Enabled: true, RetentionDays: 1, QueueSize: 16})
	t.Cleanup(rl.Close)
	rl.Record(reqlog.Event{OK: true, Status: 200, DurationMs: 12})
	p2 := New(Config{Version: "test", RequestLog: rl})
	rec2 := httptest.NewRecorder()
	p2.requestMetrics(rec2, httptest.NewRequest(http.MethodGet, "/panel/api/request_metrics", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	m := decodeBody(t, rec2)
	if _, ok := m["started_at"]; !ok {
		t.Errorf("快照缺 started_at: %v", m)
	}
	if _, ok := m["completed"]; !ok {
		t.Errorf("快照缺 completed: %v", m)
	}
	for _, k := range []string{"qps", "qps_1m", "qps_peak", "series"} {
		if _, ok := m[k]; !ok {
			t.Errorf("快照缺 %s: %v", k, m)
		}
	}
	series, ok := m["series"].([]any)
	if !ok || len(series) != 1 {
		t.Errorf("series 应为 1 个分钟点: %T %v", m["series"], m["series"])
	} else if p, ok := series[0].(map[string]any); !ok {
		t.Errorf("series 点格式不对: %v", series[0])
	} else {
		for _, k := range []string{"t", "requests", "errors", "error_rate", "avg_duration_ms"} {
			if _, ok := p[k]; !ok {
				t.Errorf("series 点缺 %s: %v", k, p)
			}
		}
	}

	// request_series：默认 60 分钟；minutes 显式指定并在上限 1440 截断。
	for _, tc := range []struct {
		query string
		want  float64
	}{
		{"", 60},
		{"?minutes=120", 120},
		{"?minutes=99999", 1440},
		{"?minutes=abc", 60},
	} {
		rec3 := httptest.NewRecorder()
		p2.requestSeries(rec3, httptest.NewRequest(http.MethodGet, "/panel/api/request_series"+tc.query, nil))
		if rec3.Code != http.StatusOK {
			t.Fatalf("requestSeries%s status=%d body=%s", tc.query, rec3.Code, rec3.Body.String())
		}
		body := decodeBody(t, rec3)
		if body["minutes"] != tc.want {
			t.Errorf("requestSeries%s minutes=%v want %v", tc.query, body["minutes"], tc.want)
		}
		if pts, ok := body["series"].([]any); !ok || len(pts) != 1 {
			t.Errorf("requestSeries%s series=%v", tc.query, body["series"])
		}
	}
}

// TestUsageHandlers usage 未接线 → 501；接线后 Save/查询都 200。
func TestUsageHandlers(t *testing.T) {
	p := New(Config{Version: "test"})
	rec := httptest.NewRecorder()
	p.usage(rec, httptest.NewRequest(http.MethodGet, "/panel/api/usage", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("nil usage 应 501，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	p.usageSave(rec, httptest.NewRequest(http.MethodPost, "/panel/api/usage/save", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("nil usage save 应 501，got %d", rec.Code)
	}

	u := usage.New(filepath.Join(t.TempDir(), "usage.json"))
	p2 := New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Usage: u})
	rec2 := httptest.NewRecorder()
	p2.usageSave(rec2, httptest.NewRequest(http.MethodPost, "/panel/api/usage/save", nil))
	if rec2.Code != http.StatusOK || decodeBody(t, rec2)["ok"] != true {
		t.Fatalf("usageSave: %d %s", rec2.Code, rec2.Body.String())
	}
	rec2 = httptest.NewRecorder()
	p2.usage(rec2, httptest.NewRequest(http.MethodGet, "/panel/api/usage?hours=24", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("usage: %d %s", rec2.Code, rec2.Body.String())
	}
}

// TestAccountDisableRevivePauseResume 账号运维四件套 + 未知 uid 404。
func TestAccountDisableRevivePauseResume(t *testing.T) {
	pl := newPoolWithAccounts("u1")
	p := New(Config{Version: "test", Pool: pl})

	if rec := callWithUID(p.accountDisable, "u1"); rec.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body.String())
	}
	if st, _ := pl.Status("u1"); !st.Disabled {
		t.Fatal("disable 后应为 disabled")
	}
	if rec := callWithUID(p.accountRevive, "u1"); rec.Code != http.StatusOK {
		t.Fatalf("revive: %d %s", rec.Code, rec.Body.String())
	}
	if st, _ := pl.Status("u1"); st.Disabled {
		t.Fatal("revive 后不应 disabled")
	}
	if rec := callWithUID(p.accountPause, "u1"); rec.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body.String())
	}
	if st, _ := pl.Status("u1"); !st.Paused {
		t.Fatal("pause 后应为 paused")
	}
	if rec := callWithUID(p.accountResume, "u1"); rec.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body.String())
	}
	if st, _ := pl.Status("u1"); st.Paused {
		t.Fatal("resume 后不应 paused")
	}

	handlers := map[string]func(http.ResponseWriter, *http.Request){
		"disable": p.accountDisable, "revive": p.accountRevive, "pause": p.accountPause, "resume": p.accountResume,
	}
	for name, h := range handlers {
		if rec := callWithUID(h, "missing"); rec.Code != http.StatusNotFound {
			t.Errorf("%s missing uid → %d, want 404", name, rec.Code)
		}
	}
}

// TestAccountRemoveDeletesCredentialFile 移除账号：出池 + 删凭证文件；重复移除 404。
func TestAccountRemoveDeletesCredentialFile(t *testing.T) {
	dir := t.TempDir()
	credPath := filepath.Join(dir, "workbuddy-u1.json")
	if err := os.WriteFile(credPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pl := pool.New("")
	pl.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999, FilePath: credPath})
	p := New(Config{Version: "test", Pool: pl})

	if rec := callWithUID(p.accountRemove, "u1"); rec.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := pl.Status("u1"); ok {
		t.Error("remove 后账号应出池")
	}
	if _, err := os.Stat(credPath); !os.IsNotExist(err) {
		t.Errorf("凭证文件应被删除: %v", err)
	}
	if rec := callWithUID(p.accountRemove, "u1"); rec.Code != http.StatusNotFound {
		t.Errorf("重复 remove 应 404, got %d", rec.Code)
	}
}

// TestAccountBalanceAndCheckin 单号余额刷新与签到（假上游），未知 uid 404。
func TestAccountBalanceAndCheckin(t *testing.T) {
	srv := cockpitImportStub(t)
	pl := newPoolWithAccounts("u1")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	p := New(Config{Version: "test", Pool: pl, Upstream: up})

	rec := callWithUID(p.accountBalance, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("balance: %d %s", rec.Code, rec.Body.String())
	}
	if m := decodeBody(t, rec); m["ok"] != true {
		t.Errorf("balance 响应: %v", m)
	}

	rec = callWithUID(p.accountCheckin, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("checkin: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["ok"] != true || m["checkin_done"] != true {
		t.Errorf("checkin 响应: %v", m)
	}
	if st, _ := pl.Status("u1"); !st.CheckinDone {
		t.Error("签到后 CheckinDone 应为 true")
	}

	if rec := callWithUID(p.accountBalance, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("balance missing → %d, want 404", rec.Code)
	}
	if rec := callWithUID(p.accountCheckin, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("checkin missing → %d, want 404", rec.Code)
	}
}

// TestPackagesEndpoint 积分包构成：按账号汇总 remain/size 并带包明细。
func TestPackagesEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"PackageName":"基础包","CycleCapacityRemain":777,"CycleCapacitySize":1000,"DeductionEndTime":1893456000000}]}}}}`))
	}))
	defer srv.Close()
	pl := newPoolWithAccounts("u1")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	p := New(Config{Version: "test", Pool: pl, Upstream: up})

	rec := httptest.NewRecorder()
	p.packages(rec, httptest.NewRequest(http.MethodGet, "/panel/api/packages", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("packages: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	accts, _ := m["accounts"].([]any)
	if len(accts) != 1 {
		t.Fatalf("accounts len=%d: %v", len(accts), m)
	}
	row := accts[0].(map[string]any)
	if row["uid"] != "u1" || row["remain"].(float64) != 777 || row["size"].(float64) != 1000 {
		t.Errorf("row=%v", row)
	}
	if packs, _ := row["packages"].([]any); len(packs) != 1 {
		t.Errorf("packages=%v", row["packages"])
	}
}

// TestToPoolCreditsAndHelpers 纯函数：快照映射、零值快照 nil、无调度器窗口为 0。
func TestToPoolCreditsAndHelpers(t *testing.T) {
	snap := upstream.ResourceSnapshot{
		Remain: 10, Total: 20, Expiring: 3, Expiring24h: 1, Expiring72h: 2,
		EarliestRemaining: 4,
		Batches:           []upstream.CreditBatch{{At: time.Unix(1, 0), Remain: 5}},
	}
	got := toPoolCredits(snap)
	if got.Remain != 10 || got.Total != 20 || got.Expiring != 3 || got.Expiring24h != 1 || got.Expiring72h != 2 || got.EarliestRemaining != 4 {
		t.Errorf("toPoolCredits 映射错误: %+v", got)
	}
	if len(got.Batches) != 1 || got.Batches[0].Remain != 5 {
		t.Errorf("Batches 映射错误: %+v", got.Batches)
	}
	if creditsSnapshotAt(nil) != nil {
		t.Error("nil pool 应返回 nil")
	}
	if creditsSnapshotAt(pool.New("")) != nil {
		t.Error("零值快照应返回 nil")
	}
	if d := (&Panel{cfg: Config{}}).expiringSoonWindow(); d != 0 {
		t.Errorf("无调度器窗口应为 0，got %v", d)
	}
}
