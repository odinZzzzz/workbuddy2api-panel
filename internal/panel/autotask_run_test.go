package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// autoRunFake：/v2/activity/growth/tasks 返回给定任务列表，其余 POST（/v2/report 等）成功。
// failReports=true 时非任务列表请求一律 500。
func autoRunFake(t *testing.T, tasksBody string, failReports bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var reportCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks") {
			_, _ = w.Write([]byte(tasksBody))
			return
		}
		reportCalls.Add(1)
		if failReports {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &reportCalls
}

func newAutoRunPanel(t *testing.T, srv *httptest.Server) (*Panel, *auth.Auth) {
	t.Helper()
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, WebBaseCN: srv.URL}
	p := New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up})
	return p, p.cfg.Pool.AuthByUID("u1")
}

func TestRunChat5(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })

	// 差额 3 条 → 上报 3 次
	srv, calls := autoRunFake(t, `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":2,"accept_status":"accepted"}]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runChat5(p, a)
	if err != nil || !strings.Contains(msg, "已补报 3 条") {
		t.Errorf("runChat5=%q err=%v", msg, err)
	}
	if calls.Load() != 3 {
		t.Errorf("上报次数=%d want 3", calls.Load())
	}

	// 已达标 → 无需上报
	srv2, calls2 := autoRunFake(t, `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`, false)
	p2, a2 := newAutoRunPanel(t, srv2)
	if msg, err := runChat5(p2, a2); err != nil || !strings.Contains(msg, "无需上报") || calls2.Load() != 0 {
		t.Errorf("已达标: msg=%q err=%v calls=%d", msg, err, calls2.Load())
	}

	// 任务不存在 → 错误
	srv3, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p3, a3 := newAutoRunPanel(t, srv3)
	if _, err := runChat5(p3, a3); err == nil || !strings.Contains(err.Error(), "任务不存在") {
		t.Errorf("任务不存在应报错: %v", err)
	}

	// 上报失败 → 返回消息（err=nil）
	srv4, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":2,"accept_status":"accepted"}]}}`, true)
	p4, a4 := newAutoRunPanel(t, srv4)
	if msg, err := runChat5(p4, a4); err != nil || !strings.Contains(msg, "失败") {
		t.Errorf("上报失败: msg=%q err=%v", msg, err)
	}
}

func TestRunDesktopAndWebReportActions(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })

	srv, calls := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	actions := []struct {
		name string
		fn   func(*Panel, *auth.Auth) (string, error)
	}{
		{"richMeow", runRichMeow},
		{"buddyApp", runBuddyApp},
		{"automationCreate", runAutomationCreate},
		{"libraryRead", runLibraryRead},
	}
	for _, act := range actions {
		msg, err := act.fn(p, a)
		if err != nil || msg == "" {
			t.Errorf("%s: msg=%q err=%v", act.name, msg, err)
		}
	}
	if calls.Load() < int32(len(actions)) {
		t.Errorf("每个动作至少一次上报，calls=%d", calls.Load())
	}

	// 上游失败 → 每个动作都应返回 error
	bad, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, true)
	pBad, aBad := newAutoRunPanel(t, bad)
	for _, act := range actions {
		if _, err := act.fn(pBad, aBad); err == nil {
			t.Errorf("%s: 上游失败应报错", act.name)
		}
	}
}

func TestRunFirstBuddy(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })

	srv, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runFirstBuddy(p, a)
	if err != nil || !strings.Contains(msg, "已领取 Buddy") {
		t.Errorf("runFirstBuddy=%q err=%v", msg, err)
	}

	bad, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, true)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := runFirstBuddy(pBad, aBad); err == nil || !strings.Contains(err.Error(), "前置上报") {
		t.Errorf("上报失败应报错: %v", err)
	}
}

func TestRunChat5DefaultTarget(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })
	// target=0 → 默认 5；current=4 → 补 1 条
	srv, calls := autoRunFake(t, `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":0,"current":4,"accept_status":"accepted"}]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runChat5(p, a)
	if err != nil || !strings.Contains(msg, "已补报 1 条") || calls.Load() != 1 {
		t.Errorf("默认 target=5: msg=%q err=%v calls=%d", msg, err, calls.Load())
	}
	_ = json.Marshal
	_ = time.Second
}
