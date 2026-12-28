package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestAutoActionIndex(t *testing.T) {
	if got := autoActionIndex("definitely_not_a_task_code"); got != 1<<20 {
		t.Errorf("未知任务应返回大值，got %d", got)
	}
	if len(autoActions) > 0 {
		if got := autoActionIndex(autoActions[0].TaskCode); got != 0 {
			t.Errorf("首个任务索引应为 0，got %d", got)
		}
	}
}

func TestIsMPTaskCode(t *testing.T) {
	if !isMPTaskCode("school_season") || !isMPTaskCode("Sequential_Tasks_1") {
		t.Error("已登记的小程序任务应返回 true")
	}
	if isMPTaskCode("not_a_mp_task") || isMPTaskCode("") {
		t.Error("未登记任务应返回 false")
	}
}

func TestAcceptStatusOr(t *testing.T) {
	if got := acceptStatusOr(nil); got != "?" {
		t.Errorf("nil 应返回 ?，got %q", got)
	}
	if got := acceptStatusOr(&upstream.Task{}); got != "?" {
		t.Errorf("空 AcceptStatus 应返回 ?，got %q", got)
	}
	if got := acceptStatusOr(&upstream.Task{AcceptStatus: "accepted"}); got != "accepted" {
		t.Errorf("got %q", got)
	}
}

func TestTaskProgressText(t *testing.T) {
	if got := taskProgressText(nil); got != "?" {
		t.Errorf("nil 应返回 ?，got %q", got)
	}
	if got := taskProgressText(&upstream.Task{Current: 2, Target: 5}); got != "2/5" {
		t.Errorf("got %q", got)
	}
	if got := taskProgressText(&upstream.Task{Claimed: true}); got != "claimed" {
		t.Errorf("got %q", got)
	}
	if got := taskProgressText(&upstream.Task{AcceptStatus: "not_accepted"}); got != "not_accepted" {
		t.Errorf("got %q", got)
	}
}

func TestTruncateStr(t *testing.T) {
	if got := truncateStr("abc", 3); got != "abc" {
		t.Errorf("got %q", got)
	}
	if got := truncateStr("abcdef", 3); got != "abc…" {
		t.Errorf("got %q", got)
	}
}

func newGrowthStub(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks") {
			_, _ = w.Write([]byte(body))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAutoActionsWithDynamic(t *testing.T) {
	srv := newGrowthStub(t, `{"code":0,"data":{"tasks":[{"task_code":"expert_new","title":"体验「新专家」","jump_url":"workbuddy://experts?expertId=ex_abc123","accept_status":"not_accepted","target":1,"current":0}]}}`)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	p := New(Config{Version: "test", Upstream: up})
	acts := p.autoActionsWithDynamic(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	found := false
	for _, a := range acts {
		if a.TaskCode == "expert_new" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应包含动态专家动作，got %d actions", len(acts))
	}
	if len(acts) != len(autoActions)+1 {
		t.Errorf("动作数=%d want %d", len(acts), len(autoActions)+1)
	}
}

func TestAutoActionsWithDynamicUpstreamError(t *testing.T) {
	srv := newGrowthStub(t, `{"code":10001,"msg":"boom"}`)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	p := New(Config{Version: "test", Upstream: up})
	acts := p.autoActionsWithDynamic(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	if len(acts) != len(autoActions) {
		t.Errorf("拉取失败应只返回静态表: got %d want %d", len(acts), len(autoActions))
	}
}
