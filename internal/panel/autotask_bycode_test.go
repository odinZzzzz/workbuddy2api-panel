package panel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestTaskByCodeAndMP(t *testing.T) {
	srv, _ := tasksFake(t, defaultTasksJSON, mpTasksJSON, `{"code":0,"data":{}}`)
	p := newTasksPanel(t, srv)
	a := p.cfg.Pool.AuthByUID("u1")

	task, err := p.taskByCode(a, "chat_5")
	if err != nil || task == nil || task.TaskCode != "chat_5" {
		t.Errorf("taskByCode(chat_5)=%v err=%v", task, err)
	}
	// mp 专属码：默认列表没有 → 回落 mp 列表
	task, err = p.taskByCode(a, "Sequential_Tasks_1")
	if err != nil || task == nil || task.TaskCode != "Sequential_Tasks_1" {
		t.Errorf("taskByCode(mp 码) 应回落 mp 列表: %v err=%v", task, err)
	}
	if task, err = p.taskByCode(a, "unknown_code"); err != nil || task != nil {
		t.Errorf("未知码应返回 nil,nil: %v %v", task, err)
	}
	if task, err = p.taskByCodeMP(a, "Sequential_Tasks_1"); err != nil || task == nil {
		t.Errorf("taskByCodeMP=%v err=%v", task, err)
	}
	if task, err = p.taskByCodeMP(a, "chat_5"); err != nil || task != nil {
		t.Errorf("mp 列表里没有 chat_5 应 nil: %v %v", task, err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	up := &upstream.Client{HTTP: bad.Client(), ChatBaseCN: bad.URL, BillingBaseCN: bad.URL}
	pBad := New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up})
	if _, err := pBad.taskByCode(pBad.cfg.Pool.AuthByUID("u1"), "chat_5"); err == nil {
		t.Error("上游失败时 taskByCode 应报错")
	}
	if _, err := pBad.taskByCodeMP(pBad.cfg.Pool.AuthByUID("u1"), "Sequential_Tasks_1"); err == nil {
		t.Error("上游失败时 taskByCodeMP 应报错")
	}
}

func TestTaskByCodeWaiting(t *testing.T) {
	oldAttempts, oldGap := claimPollAttempts, claimPollGap
	claimPollAttempts, claimPollGap = 3, time.Millisecond
	t.Cleanup(func() { claimPollAttempts, claimPollGap = oldAttempts, oldGap })

	const claimable = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`
	const notClaimable = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":2,"accept_status":"accepted"}]}}`

	newPollPanel := func(t *testing.T, respond func(n int) (int, string)) (*Panel, *atomic.Int32) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := int(calls.Add(1))
			code, body := respond(n)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
		return New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up}), &calls
	}

	// 已达标 → 立即返回，不轮询
	p, calls := newPollPanel(t, func(n int) (int, string) { return http.StatusOK, claimable })
	task, err := p.taskByCodeWaiting(p.cfg.Pool.AuthByUID("u1"), "chat_5")
	if err != nil || task == nil || !task.Claimable || calls.Load() != 1 {
		t.Errorf("已达成立即返回: task=%v err=%v calls=%d", task, err, calls.Load())
	}

	// 第 2 次回读才达标 → 轮询拿到
	p, calls = newPollPanel(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, notClaimable
		}
		return http.StatusOK, claimable
	})
	task, err = p.taskByCodeWaiting(p.cfg.Pool.AuthByUID("u1"), "chat_5")
	if err != nil || task == nil || !task.Claimable || calls.Load() != 2 {
		t.Errorf("轮询后达标: task=%v err=%v calls=%d", task, err, calls.Load())
	}

	// 一直未达标 → 预算耗尽返回最后一次结果
	p, calls = newPollPanel(t, func(n int) (int, string) { return http.StatusOK, notClaimable })
	task, err = p.taskByCodeWaiting(p.cfg.Pool.AuthByUID("u1"), "chat_5")
	if err != nil || task == nil || task.Claimable || calls.Load() != 3 {
		t.Errorf("预算耗尽: task=%v err=%v calls=%d", task, err, calls.Load())
	}

	// 轮询期间查询失败 → 不覆盖已拿到的结果（nil err）
	p, calls = newPollPanel(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, notClaimable
		}
		return http.StatusInternalServerError, "boom"
	})
	task, err = p.taskByCodeWaiting(p.cfg.Pool.AuthByUID("u1"), "chat_5")
	if err != nil || task == nil || task.Claimable || calls.Load() != 2 {
		t.Errorf("轮询失败返回原结果: task=%v err=%v calls=%d", task, err, calls.Load())
	}
}

func TestAcceptWithVerifyMP(t *testing.T) {
	old := mpActionGap
	mpActionGap = 0
	t.Cleanup(func() { mpActionGap = old })

	build := func(t *testing.T, statuses []string, acceptFail bool) (*Panel, *atomic.Int32, *atomic.Int32) {
		var listCalls, acceptCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks/accept"):
				acceptCalls.Add(1)
				if acceptFail {
					http.Error(w, "boom", http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
			case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks"):
				if r.Header.Get("X-Client-Platform") == "miniprogram" {
					n := int(listCalls.Add(1))
					st := statuses[len(statuses)-1]
					if n-1 < len(statuses) {
						st = statuses[n-1]
					}
					fmt.Fprintf(w, `{"code":0,"data":{"tasks":[{"task_code":"Sequential_Tasks_1","target":1,"current":0,"accept_status":%q}]}}`, st)
					return
				}
				_, _ = w.Write([]byte(`{"code":0,"data":{"tasks":[]}}`))
			default:
				http.Error(w, "nf", http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
		return New(Config{Version: "test", Pool: newPoolWithAccounts("u1"), Upstream: up}), &listCalls, &acceptCalls
	}

	// 首次回读即登记生效 → true
	p, listCalls, acceptCalls := build(t, []string{"accepted"}, false)
	if !p.acceptWithVerifyMP(p.cfg.Pool.AuthByUID("u1"), "Sequential_Tasks_1") {
		t.Error("回读 accepted 应返回 true")
	}
	if acceptCalls.Load() != 1 || listCalls.Load() != 1 {
		t.Errorf("accept=%d list=%d", acceptCalls.Load(), listCalls.Load())
	}

	// 第一次回读 not_accepted，第二次 accepted → 重试一次后 true
	p, listCalls, acceptCalls = build(t, []string{"not_accepted", "accepted"}, false)
	if !p.acceptWithVerifyMP(p.cfg.Pool.AuthByUID("u1"), "Sequential_Tasks_1") {
		t.Error("重试后生效应返回 true")
	}
	if acceptCalls.Load() != 2 || listCalls.Load() != 2 {
		t.Errorf("重试: accept=%d list=%d", acceptCalls.Load(), listCalls.Load())
	}

	// 一直未生效 → false，尝试 2 次
	p, _, acceptCalls = build(t, []string{"not_accepted"}, false)
	if p.acceptWithVerifyMP(p.cfg.Pool.AuthByUID("u1"), "Sequential_Tasks_1") {
		t.Error("始终未生效应返回 false")
	}
	if acceptCalls.Load() != 2 {
		t.Errorf("应尝试 2 次，got %d", acceptCalls.Load())
	}

	// accept 报错 → false
	p, _, _ = build(t, []string{"accepted"}, true)
	if p.acceptWithVerifyMP(p.cfg.Pool.AuthByUID("u1"), "Sequential_Tasks_1") {
		t.Error("accept 报错应返回 false")
	}
}
