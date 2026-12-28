package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestGrowthPending(t *testing.T) {
	cases := []struct {
		name string
		task upstream.Task
		want bool
	}{
		{"claimed", upstream.Task{TaskCode: "chat_5", Claimed: true}, false},
		{"locked", upstream.Task{TaskCode: "chat_5", Locked: true}, false},
		{"actionable", upstream.Task{TaskCode: "chat_5", AcceptStatus: "not_accepted"}, true},
		{"unknown-code", upstream.Task{TaskCode: "unknown_task"}, false},
		{"dynamic-expert", upstream.Task{TaskCode: "expert_new", JumpURL: "workbuddy://experts?expertId=ex_abc123"}, true},
	}
	for _, c := range cases {
		if got := growthPending(c.task); got != c.want {
			t.Errorf("%s: growthPending=%v want %v", c.name, got, c.want)
		}
	}
}

func TestTasksScanAll(t *testing.T) {
	srv, _ := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{}}`)
	pl := newPoolWithAccounts("u1", "u2")
	pl.Disable("u2", "test-disable")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, WebBaseCN: srv.URL}
	p := New(Config{Version: "test", Pool: pl, Upstream: up})

	rec := httptest.NewRecorder()
	p.tasksScanAll(rec, httptest.NewRequest(http.MethodGet, "/panel/api/tasks/scan_all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("tasksScanAll: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["ok"] != true || m["pending_count"].(float64) != 2 {
		t.Fatalf("pending_count 应为 2（chat_5 + mp Sequential_Tasks_1）: %v", m)
	}
	accts, _ := m["accounts"].([]any)
	if len(accts) != 2 {
		t.Fatalf("accounts=%d", len(accts))
	}
	first := accts[0].(map[string]any)
	growth, _ := first["growth"].([]any)
	if len(growth) != 2 {
		t.Errorf("u1 应有 2 个待办: %v", first)
	}
	second := accts[1].(map[string]any)
	if _, ok := second["growth"]; ok {
		t.Errorf("disabled 账号不应有 growth: %v", second)
	}
}

func TestTasksRunQueueNoPendingAndConflict(t *testing.T) {
	srv, _ := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{}}`)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, WebBaseCN: srv.URL}
	// 空池 → 无待办
	p := New(Config{Version: "test", Pool: pool.New(""), Upstream: up})
	rec := httptest.NewRecorder()
	p.tasksRunQueue(rec, httptest.NewRequest(http.MethodPost, "/panel/api/tasks/run_queue", strings.NewReader(`{"concurrency":9,"growth":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("run_queue: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["started"] != false {
		t.Errorf("空池应 started=false: %v", m)
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "没有待办") {
		t.Errorf("message=%q", msg)
	}
	if q := p.queue(); q.running {
		t.Error("无待办应回滚 running=false")
	}

	// 已在执行 → 409
	q := p.queue()
	q.mu.Lock()
	q.running = true
	q.mu.Unlock()
	rec = httptest.NewRecorder()
	p.tasksRunQueue(rec, httptest.NewRequest(http.MethodPost, "/panel/api/tasks/run_queue", nil))
	if rec.Code != http.StatusConflict {
		t.Errorf("running 时应 409，got %d %s", rec.Code, rec.Body.String())
	}
	q.mu.Lock()
	q.running = false
	q.mu.Unlock()

	// 调度器回调：空池安全跳过
	p.RunGrowthQueueOnce()
}

func TestQueueHelpersAndStatus(t *testing.T) {
	p := New(Config{Version: "test"})
	q := p.queue()
	q.items = []queueItem{
		{UID: "u1", Code: "a", Status: "pending"},
		{UID: "u2", Code: "b", Status: "pending"},
		{UID: "u1", Code: "c", Status: "pending"},
	}
	q.conc = 2
	q.seq = 3
	q.running = true
	q.startedAt = time.Now()

	uid, kind, code := q.snapshotAt(0)
	if uid != "u1" || kind != "" || code != "a" {
		t.Errorf("snapshotAt=%q %q %q", uid, kind, code)
	}
	p.queueMarkAt(0, "done", "ok")
	if q.items[0].Status != "done" || q.items[0].Message != "ok" {
		t.Errorf("queueMarkAt: %+v", q.items[0])
	}
	p.queueSet(q, "u1", func(it *queueItem) { it.Status = "skipped" })
	if q.items[0].Status != "skipped" || q.items[2].Status != "skipped" || q.items[1].Status != "pending" {
		t.Errorf("queueSet: %+v", q.items)
	}

	rec := httptest.NewRecorder()
	p.tasksQueueStatus(rec, httptest.NewRequest(http.MethodGet, "/panel/api/tasks/queue", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("tasksQueueStatus: %d", rec.Code)
	}
	m := decodeBody(t, rec)
	if m["total"].(float64) != 3 || m["conc"].(float64) != 2 || m["running"] != true || m["started"] != true || m["seq"].(float64) != 3 {
		t.Errorf("queue status: %v", m)
	}
	if len(m["items"].([]any)) != 3 {
		t.Errorf("items=%v", m["items"])
	}
}

func TestAcceptPendingTasks(t *testing.T) {
	srv, accepted := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{}}`)
	p := newTasksPanel(t, srv)
	a := p.cfg.Pool.AuthByUID("u1")
	if n := p.acceptPendingTasks(a); n != 1 {
		t.Errorf("应接受 chat_5 共 1 个，got %d", n)
	}
	if len(*accepted) != 1 || (*accepted)[0] != "chat_5" {
		t.Errorf("accepted=%v", *accepted)
	}

	// 全部已接受 → 0
	allDone := `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":1,"current":1,"accept_status":"accepted"}]}}`
	srv2, _ := tasksFake(t, allDone, `{"code":0,"data":{"tasks":[]}}`, `{"code":0,"data":{}}`)
	p2 := newTasksPanel(t, srv2)
	if n := p2.acceptPendingTasks(p2.cfg.Pool.AuthByUID("u1")); n != 0 {
		t.Errorf("全部已接受应 0，got %d", n)
	}

	// 上游失败 → 0（不阻塞）
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	up := &upstream.Client{HTTP: bad.Client(), ChatBaseCN: bad.URL, BillingBaseCN: bad.URL}
	p3 := New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up})
	if n := p3.acceptPendingTasks(p3.cfg.Pool.AuthByUID("u1")); n != 0 {
		t.Errorf("上游失败应 0，got %d", n)
	}
}

func TestSchoolVouchersHandler(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/portal/activity/school/vouchers") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[{"grant_id":1,"sku_code":"kfc_ice_cream","prize_name":"冰淇淋","code":"ABC123"}]}}`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	pl := newPoolWithAccounts("u1")
	pl.Add(&auth.Auth{UID: "g1", Domain: "workbuddy.ai", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	pl.Disable("u3", "x") // disabled 占位也不算
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	p := New(Config{Version: "test", Pool: pl, Upstream: up})

	rec := httptest.NewRecorder()
	p.schoolVouchers(rec, httptest.NewRequest(http.MethodGet, "/panel/api/school/vouchers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("schoolVouchers: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	rows, _ := m["accounts"].([]any)
	if len(rows) != 2 {
		t.Fatalf("应返回 2 个账号（cn + global），got %d: %v", len(rows), rows)
	}
	byUID := map[string]map[string]any{}
	for _, r := range rows {
		row := r.(map[string]any)
		byUID[row["uid"].(string)] = row
	}
	if v, _ := byUID["u1"]["vouchers"].([]any); len(v) != 1 {
		t.Errorf("u1 应有 1 张券: %v", byUID["u1"])
	}
	if errStr, _ := byUID["g1"]["error"].(string); !strings.Contains(errStr, "global") {
		t.Errorf("global 账号应标 error: %v", byUID["g1"])
	}
}
