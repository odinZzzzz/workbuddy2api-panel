package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func callWithUIDBody(h func(http.ResponseWriter, *http.Request), uid, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
	r.SetPathValue("uid", uid)
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

// tasksFake 假成长任务上游：默认列表 / mp 列表 / accept 记录 / claim 响应。
func tasksFake(t *testing.T, defaultTasks, mpTasks, claimBody string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var accepted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks") && r.Method == http.MethodGet:
			if r.Header.Get("X-Client-Platform") == "miniprogram" {
				_, _ = w.Write([]byte(mpTasks))
			} else {
				_, _ = w.Write([]byte(defaultTasks))
			}
		case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks/accept"):
			var body struct {
				TaskCodes []string `json:"task_codes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			accepted = append(accepted, body.TaskCodes...)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		case strings.HasSuffix(r.URL.Path, "/claim"):
			_, _ = w.Write([]byte(claimBody))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &accepted
}

func newTasksPanel(t *testing.T, srv *httptest.Server) *Panel {
	t.Helper()
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, WebBaseCN: srv.URL}
	return New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up})
}

const defaultTasksJSON = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":2,"accept_status":"not_accepted"},{"task_code":"already_done","target":1,"current":1,"accept_status":"claimed"}]}}`
const mpTasksJSON = `{"code":0,"data":{"tasks":[{"task_code":"Sequential_Tasks_1","target":1,"current":0,"accept_status":"not_accepted"}]}}`

func TestAccountTasks(t *testing.T) {
	srv, _ := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{"credit":5,"energy":2}}`)
	p := newTasksPanel(t, srv)

	if rec := callWithUID(p.accountTasks, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing uid → %d, want 404", rec.Code)
	}
	rec := callWithUID(p.accountTasks, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("accountTasks: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	tasks, _ := m["tasks"].([]any)
	if len(tasks) != 3 {
		t.Fatalf("应合并默认 2 + mp 1 个任务，got %d: %v", len(tasks), m["tasks"])
	}
	autoTasks, _ := m["auto_tasks"].(map[string]any)
	if _, ok := autoTasks["chat_5"]; !ok {
		t.Errorf("auto_tasks 应包含有自动动作的 chat_5: %v", autoTasks)
	}
}

func TestAccountTaskAcceptAndClaim(t *testing.T) {
	srv, accepted := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{"credit":5,"energy":2}}`)
	p := newTasksPanel(t, srv)

	if rec := callWithUID(p.accountTaskAccept, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing uid → %d, want 404", rec.Code)
	}
	if rec := callWithUID(p.accountTaskAccept, "u1"); rec.Code != http.StatusBadRequest {
		t.Errorf("空 task_codes 应 400，got %d", rec.Code)
	}
	rec := callWithUIDBody(p.accountTaskAccept, "u1", `{"task_codes":["chat_5"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("accountTaskAccept: %d %s", rec.Code, rec.Body.String())
	}
	if len(*accepted) != 1 || (*accepted)[0] != "chat_5" {
		t.Errorf("accept 应上传 chat_5: %v", *accepted)
	}

	if rec := callWithUID(p.accountTaskClaim, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing uid → %d, want 404", rec.Code)
	}
	if rec := callWithUID(p.accountTaskClaim, "u1"); rec.Code != http.StatusBadRequest {
		t.Errorf("空 task_code 应 400，got %d", rec.Code)
	}
	rec = callWithUIDBody(p.accountTaskClaim, "u1", `{"task_code":"chat_5"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["credit"].(float64) != 5 || m["energy"].(float64) != 2 {
		t.Errorf("claim 响应: %v", m)
	}

	// mp 任务码走 ClaimRewardMP 路径
	rec = callWithUIDBody(p.accountTaskClaim, "u1", `{"task_code":"Sequential_Tasks_1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mp claim: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAccountTaskClaimAlreadyClaimedAndError(t *testing.T) {
	srv, _ := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{"already_claimed":true}}`)
	p := newTasksPanel(t, srv)
	rec := callWithUIDBody(p.accountTaskClaim, "u1", `{"task_code":"chat_5"}`)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["already_claimed"] != true {
		t.Errorf("已领取应 200 already_claimed: %d %s", rec.Code, rec.Body.String())
	}

	srv2, _ := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":10001,"msg":"task not completed"}`)
	p2 := newTasksPanel(t, srv2)
	rec = callWithUIDBody(p2.accountTaskClaim, "u1", `{"task_code":"chat_5"}`)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("上游拒绝应 502，got %d %s", rec.Code, rec.Body.String())
	}
}

func TestTaskAcceptAll(t *testing.T) {
	old := acceptBatchGap
	acceptBatchGap = 0
	t.Cleanup(func() { acceptBatchGap = old })

	srv, accepted := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{}}`)
	p := newTasksPanel(t, srv)

	if rec := callWithUID(p.taskAcceptAll, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing uid → %d, want 404", rec.Code)
	}
	rec := callWithUID(p.taskAcceptAll, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("taskAcceptAll: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["accepted"].(float64) != 2 {
		t.Errorf("应接受 chat_5 + mp 任务共 2 个: %v", m)
	}
	if !containsAll(strings.Join(*accepted, ","), "chat_5", "Sequential_Tasks_1") {
		t.Errorf("accept 记录: %v", *accepted)
	}

	// 所有任务已接受 → accepted=0 且带 message
	allDone := `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`
	emptyMP := `{"code":0,"data":{"tasks":[]}}`
	srv2, _ := tasksFake(t, allDone, emptyMP, `{"code":0,"data":{}}`)
	p2 := newTasksPanel(t, srv2)
	rec = callWithUID(p2.taskAcceptAll, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("all accepted: %d %s", rec.Code, rec.Body.String())
	}
	m = decodeBody(t, rec)
	if m["accepted"].(float64) != 0 || m["message"] == nil {
		t.Errorf("全部已接受应 accepted=0 + message: %v", m)
	}

	// 上游列表失败 → 502
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	p3 := newTasksPanel(t, bad)
	if rec := callWithUID(p3.taskAcceptAll, "u1"); rec.Code != http.StatusBadGateway {
		t.Errorf("上游失败应 502，got %d", rec.Code)
	}
	if rec := callWithUID(p3.accountTasks, "u1"); rec.Code != http.StatusBadGateway {
		t.Errorf("accountTasks 上游失败应 502，got %d", rec.Code)
	}
}

func TestSleepCtx(t *testing.T) {
	ctx := context.Background()
	if !sleepCtx(ctx, 0) {
		t.Error("d<=0 且 ctx 未取消应 true")
	}
	if !sleepCtx(ctx, time.Millisecond) {
		t.Error("短等待应 true")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepCtx(cancelled, 0) {
		t.Error("d<=0 且 ctx 已取消应 false")
	}
	if sleepCtx(cancelled, time.Hour) {
		t.Error("已取消 ctx 长等待应 false")
	}
}

func TestQQBotArchiveProxies(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"entries":[]}`))
	}))
	t.Cleanup(srv.Close)

	p := New(Config{Version: "test", QQBotAdminURL: srv.URL, QQBotAdminToken: "tok"})
	rec := httptest.NewRecorder()
	p.qqbotArchive(rec, httptest.NewRequest(http.MethodGet, "/panel/api/qqbot/archive?group=1&limit=5", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"entries":[]`) {
		t.Fatalf("qqbotArchive 代理失败: %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	path, query, auth := gotPath, gotQuery, gotAuth
	mu.Unlock()
	if path != "/admin/api/archive" || query != "group=1&limit=5" {
		t.Errorf("代理路径/查询不符: path=%q query=%q", path, query)
	}
	if auth != "Bearer tok" {
		t.Errorf("应带 admin token: %q", auth)
	}

	rec = httptest.NewRecorder()
	p.qqbotArchiveStats(rec, httptest.NewRequest(http.MethodGet, "/panel/api/qqbot/archive/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("qqbotArchiveStats: %d", rec.Code)
	}
	mu.Lock()
	path = gotPath
	mu.Unlock()
	if path != "/admin/api/archive/stats" {
		t.Errorf("stats 路径不符: %q", path)
	}

	// 未配置 admin url → 501
	p2 := New(Config{Version: "test"})
	rec = httptest.NewRecorder()
	p2.qqbotArchive(rec, httptest.NewRequest(http.MethodGet, "/panel/api/qqbot/archive", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("未配置应 501，got %d", rec.Code)
	}
}
