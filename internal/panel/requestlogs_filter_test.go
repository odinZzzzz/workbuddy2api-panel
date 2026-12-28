package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

func writeRequestArchive(t *testing.T, dir string, events ...reqlog.Event) {
	t.Helper()
	var buf bytes.Buffer
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "requests-2026-12-28.jsonl"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRequestLogsFiltersAndLimit(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeRequestArchive(t, dir,
		reqlog.Event{Time: now.Add(-2 * time.Hour), RequestID: "r1", Path: "/v1/chat/completions", Account: "nick(u1)", Model: "cn:a", Status: 200, OK: true, Outcome: reqlog.OutcomeSuccess, ClientIP: "1.1.1.1", UserAgent: "ua-1"},
		reqlog.Event{Time: now.Add(-time.Hour), RequestID: "r2", Path: "/v1/chat/completions", Account: "nick(u2)", Model: "cn:b", Status: 429, OK: false, Outcome: "rate_limited", ClientIP: "2.2.2.2", UserAgent: "ua-2"},
	)
	rl := reqlog.New(reqlog.Config{Dir: dir, Enabled: true, RetentionDays: 1, QueueSize: 4})
	t.Cleanup(rl.Close)
	p := New(Config{Version: "test", RequestLog: rl})

	// 未接线 → 501
	if rec := httptest.NewRecorder(); true {
		New(Config{Version: "test"}).requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs", nil))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("nil recorder 应 501，got %d", rec.Code)
		}
	}

	// 无参数：默认 limit=200，两条都返回（按时间倒序）
	rec := httptest.NewRecorder()
	p.requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("requestLogs: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["limit"].(float64) != 200 {
		t.Errorf("默认 limit=200: %v", m["limit"])
	}
	if entries, _ := m["entries"].([]any); len(entries) != 2 {
		t.Errorf("entries=%v", m["entries"])
	}

	// limit 解析：非法 → 默认 200；>1000 → 钳到 1000；合法小值生效
	for _, tc := range []struct {
		q    string
		want float64
	}{
		{"?limit=abc", 200}, {"?limit=0", 200}, {"?limit=5000", 1000}, {"?limit=1", 1},
	} {
		rec = httptest.NewRecorder()
		p.requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs"+tc.q, nil))
		if got := decodeBody(t, rec)["limit"].(float64); got != tc.want {
			t.Errorf("%s limit=%v want %v", tc.q, got, tc.want)
		}
	}

	// 字段过滤（Outcome 为精确匹配，其余字符串字段为包含匹配）
	rec = httptest.NewRecorder()
	p.requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs?outcome=rate_limited&account=u2&model=cn:b&client_ip=2.2&user_agent=ua-2", nil))
	m = decodeBody(t, rec)
	if entries, _ := m["entries"].([]any); len(entries) != 1 {
		t.Errorf("过滤应只命中 r2: %v", m["entries"])
	} else if e := entries[0].(map[string]any); e["request_id"] != "r2" {
		t.Errorf("命中的应是 r2: %v", e["request_id"])
	}

	// 时间区间（unix 秒）：from 只保后一条；to 只保前一条
	cut := now.Add(-90 * time.Minute).Unix()
	rec = httptest.NewRecorder()
	p.requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs?from="+strconv.FormatInt(cut, 10), nil))
	if entries, _ := decodeBody(t, rec)["entries"].([]any); len(entries) != 1 {
		t.Errorf("from 之后应只有 r2: %v", entries)
	}
	rec = httptest.NewRecorder()
	p.requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs?to="+strconv.FormatInt(cut, 10), nil))
	if entries, _ := decodeBody(t, rec)["entries"].([]any); len(entries) != 1 {
		t.Errorf("to 之前应只有 r1: %v", entries)
	}

	// 无命中：返回空数组而不是 null
	rec = httptest.NewRecorder()
	p.requestLogs(rec, httptest.NewRequest(http.MethodGet, "/panel/api/request_logs?outcome=nomatch_xyz", nil))
	m = decodeBody(t, rec)
	if entries, ok := m["entries"].([]any); !ok || len(entries) != 0 {
		t.Errorf("空结果应为 []: %v", m["entries"])
	}
}
