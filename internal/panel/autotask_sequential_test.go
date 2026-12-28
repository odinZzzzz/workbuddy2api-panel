package panel

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mpTaskJSON(code, status string, current, target int64) string {
	return fmt.Sprintf(`{"code":0,"data":{"tasks":[{"task_code":%q,"target":%d,"current":%d,"accept_status":%q}]}}`,
		code, target, current, status)
}

// seqStub 状态化假上游：mp 任务列表按调用次数返回 listBodies（超出取最后一个）；
// accept / claim 返回固定成功信封；/v2/report 按 failReport 成功或 500。
func seqStub(t *testing.T, listBodies []string, claimBody string, failReport bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v2/report"):
			if failReport {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks/accept"):
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks"):
			n := int(listCalls.Add(1))
			body := listBodies[len(listBodies)-1]
			if n-1 < len(listBodies) {
				body = listBodies[n-1]
			}
			_, _ = w.Write([]byte(body))
		case strings.HasSuffix(r.URL.Path, "/claim"):
			_, _ = w.Write([]byte(claimBody))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &listCalls
}

func TestRunSequentialEventTask(t *testing.T) {
	oldGap, oldMP := claimPollGap, mpActionGap
	claimPollGap, mpActionGap = time.Millisecond, 0
	t.Cleanup(func() { claimPollGap, mpActionGap = oldGap, oldMP })

	const code = "Sequential_Tasks_4"
	const claimOK = `{"code":0,"data":{"credit":7,"energy":3}}`
	okPrimary := func() error { return nil }
	noList := `{"code":0,"data":{"tasks":[]}}`

	// 上游列表失败 → 报错
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := pBad.runSequentialEventTask(aBad, code, okPrimary, nil); err == nil {
		t.Error("列表失败应报错")
	}

	// 未下发
	srv, _ := seqStub(t, []string{noList}, claimOK, false)
	p, a := newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, okPrimary, nil); err != nil || !strings.Contains(msg, "mp 口径未下发") {
		t.Errorf("未下发: %q %v", msg, err)
	}

	// 已领取
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "claimed", 1, 1)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, okPrimary, nil); err != nil || msg != "已领取" {
		t.Errorf("claimed: %q %v", msg, err)
	}

	// 已达标 → 直接领奖
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "accepted", 1, 1)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, okPrimary, nil); err != nil || !strings.Contains(msg, "已领取奖励（+7c +3e）") {
		t.Errorf("已达标领奖: %q %v", msg, err)
	}

	// accept 后仍未登记 → 提示
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "not_accepted", 0, 1)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, okPrimary, nil); err != nil || !strings.Contains(msg, "accept 未登记生效") {
		t.Errorf("accept 未生效: %q %v", msg, err)
	}

	// primary 失败
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "accepted", 0, 2)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, func() error { return errors.New("boom") }, nil); err != nil || !strings.Contains(msg, "判据上报失败") {
		t.Errorf("primary 失败: %q %v", msg, err)
	}

	// 上报后未点亮（两轮轮询都未达标）
	srv, calls := seqStub(t, []string{mpTaskJSON(code, "accepted", 0, 2)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, okPrimary, nil); err != nil || !strings.Contains(msg, "已上报但进度未点亮") {
		t.Errorf("未点亮: %q %v", msg, err)
	}
	if calls.Load() != 3 {
		t.Errorf("初始 1 次 + 轮询 2 次，got %d", calls.Load())
	}

	// fallback 后达标 → 领奖
	srv, _ = seqStub(t, []string{
		mpTaskJSON(code, "accepted", 0, 2),
		mpTaskJSON(code, "accepted", 0, 2),
		mpTaskJSON(code, "accepted", 2, 2),
	}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	fbCalled := false
	msg, err := p.runSequentialEventTask(a, code, okPrimary, func() error { fbCalled = true; return nil })
	if err != nil || !strings.Contains(msg, "任务点亮并领取奖励（+7c +3e）") || !fbCalled {
		t.Errorf("fallback 后领奖: %q %v fb=%v", msg, err, fbCalled)
	}

	// 轮询后已 claimed → 本轮已入账
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "accepted", 0, 2), mpTaskJSON(code, "claimed", 2, 2)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runSequentialEventTask(a, code, okPrimary, nil); err != nil || !strings.Contains(msg, "本轮已入账（claimed）") {
		t.Errorf("claimed 后: %q %v", msg, err)
	}

	// 领奖失败 → 报错
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "accepted", 1, 1)}, `{"code":10001,"msg":"not completed"}`, false)
	p, a = newAutoRunPanel(t, srv)
	if _, err := p.runSequentialEventTask(a, code, okPrimary, nil); err == nil {
		t.Error("领奖失败应报错")
	}
}

func TestRunMPMiniChatTask(t *testing.T) {
	oldGap, oldMP, oldChat := claimPollGap, mpActionGap, mpChatEventGap
	claimPollGap, mpActionGap, mpChatEventGap = time.Millisecond, 0, -20*time.Second
	t.Cleanup(func() { claimPollGap, mpActionGap, mpChatEventGap = oldGap, oldMP, oldChat })

	const code = "Sequential_Tasks_1"
	const claimOK = `{"code":0,"data":{"credit":7,"energy":3}}`
	noList := `{"code":0,"data":{"tasks":[]}}`

	// 列表失败 → 报错
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := pBad.runMPMiniChatTask(aBad, code, false); err == nil {
		t.Error("列表失败应报错")
	}

	// 未下发
	srv, _ := seqStub(t, []string{noList}, claimOK, false)
	p, a := newAutoRunPanel(t, srv)
	if msg, err := p.runMPMiniChatTask(a, code, false); err != nil || !strings.Contains(msg, "mp 口径未下发") {
		t.Errorf("未下发: %q %v", msg, err)
	}

	// 已领取
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "claimed", 1, 1)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runMPMiniChatTask(a, code, false); err != nil || msg != "已领取" {
		t.Errorf("claimed: %q %v", msg, err)
	}

	// not_accepted → accept → 回读已达标 → 领奖
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "not_accepted", 0, 1), mpTaskJSON(code, "accepted", 1, 1)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runMPMiniChatTask(a, code, false); err != nil || !strings.Contains(msg, "已领取奖励（+7c +3e）") {
		t.Errorf("accept 后领奖: %q %v", msg, err)
	}

	// accepted 未达标 → 上报 2 次 → 轮询达标 → 领奖
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "accepted", 0, 2), mpTaskJSON(code, "accepted", 2, 2)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runMPMiniChatTask(a, code, true); err != nil || !strings.Contains(msg, "任务点亮并领取奖励（+7c +3e）") {
		t.Errorf("上报后领奖: %q %v", msg, err)
	}

	// 上报后未点亮
	srv, calls := seqStub(t, []string{mpTaskJSON(code, "accepted", 0, 2)}, claimOK, false)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runMPMiniChatTask(a, code, false); err != nil || !strings.Contains(msg, "已上报 2 次但进度未达 0/2") {
		t.Errorf("未点亮: %q %v", msg, err)
	}
	if calls.Load() != 3 {
		t.Errorf("初始 1 次 + 轮询 2 次，got %d", calls.Load())
	}

	// 上报失败 → 中断消息
	srv, _ = seqStub(t, []string{mpTaskJSON(code, "accepted", 0, 2)}, claimOK, true)
	p, a = newAutoRunPanel(t, srv)
	if msg, err := p.runMPMiniChatTask(a, code, false); err != nil || !strings.Contains(msg, "次上报后中断") {
		t.Errorf("上报失败: %q %v", msg, err)
	}
}
