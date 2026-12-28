package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunFirstBuddyIncompleteBranch(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })

	// buddy/first 返回 400 + 「task not completed yet」marker → 领养门槛未过
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/activity/growth/buddy/first") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":1,"msg":"first_buddy task not completed yet"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runFirstBuddy(p, a)
	if err != nil || !strings.Contains(msg, "领养门槛未过") {
		t.Errorf("门槛未过: %q %v", msg, err)
	}

	// 同意协议失败 → 报错
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/activity/growth/buddy/agreement") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	t.Cleanup(srv2.Close)
	p2, a2 := newAutoRunPanel(t, srv2)
	if _, err := runFirstBuddy(p2, a2); err == nil || !strings.Contains(err.Error(), "同意协议") {
		t.Errorf("同意协议失败应报错: %v", err)
	}

	// 领取 Buddy 失败（非 marker 错误）→ 报错
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/activity/growth/buddy/first") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	t.Cleanup(srv3.Close)
	p3, a3 := newAutoRunPanel(t, srv3)
	if _, err := runFirstBuddy(p3, a3); err == nil || !strings.Contains(err.Error(), "领取 Buddy") {
		t.Errorf("领取 Buddy 失败应报错: %v", err)
	}
}

// blackCatNow 是 runBlackCat 的时间源（autotask.go 声明），这里替换为固定时间以覆盖白天/夜间分支。

func TestRunBlackCatDaytime(t *testing.T) {
	old := blackCatNow
	t.Cleanup(func() { blackCatNow = old })
	blackCatNow = func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local) }

	srv, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runBlackCat(p, a)
	if err != nil || !strings.Contains(msg, "当前不在 23:00–08:00 计数窗口") {
		t.Errorf("白天应提示不在窗口: %q %v", msg, err)
	}
}

func TestRunBlackCatNight(t *testing.T) {
	old := blackCatNow
	t.Cleanup(func() { blackCatNow = old })
	blackCatNow = func() time.Time { return time.Date(2026, 12, 28, 23, 30, 0, 0, time.Local) }

	// 夜间 + black_cat 已达标 → 无需补足
	srv, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[{"task_code":"black_cat","target":3,"current":3,"accept_status":"accepted"}]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	if msg, err := runBlackCat(p, a); err != nil || !strings.Contains(msg, "进度已达标，无需补足") {
		t.Errorf("夜间已达标: %q %v", msg, err)
	}

	// 夜间 + 任务列表失败 → 报错
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := runBlackCat(pBad, aBad); err == nil {
		t.Error("列表失败应报错")
	}
}

func TestTaskByCodeWaitingNotFound(t *testing.T) {
	oldGap := claimPollGap
	claimPollGap = time.Millisecond
	t.Cleanup(func() { claimPollGap = oldGap })

	srv, _ := seqStub(t, []string{`{"code":0,"data":{"tasks":[]}}`}, claim7JSON, false)
	p, a := newAutoRunPanel(t, srv)
	task, err := p.taskByCodeWaiting(a, "chat_5")
	if err != nil || task != nil {
		t.Errorf("未找到应返回 nil,nil: %v %v", task, err)
	}
}
