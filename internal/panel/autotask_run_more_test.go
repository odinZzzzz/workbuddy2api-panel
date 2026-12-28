package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunPlaybookPromptCreateCanvasTemplateUse(t *testing.T) {
	srv, calls := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, a := newAutoRunPanel(t, srv)

	if msg, err := runPlaybookPrompt(p, a); err != nil || !strings.Contains(msg, "playbook") {
		t.Errorf("runPlaybookPrompt=%q err=%v", msg, err)
	}
	if msg, err := runCreateCanvas(p, a); err != nil || !strings.Contains(msg, "canvas") {
		t.Errorf("runCreateCanvas=%q err=%v", msg, err)
	}
	if msg, err := runTemplateUse(p, a); err != nil || !strings.Contains(msg, "template_used") {
		t.Errorf("runTemplateUse=%q err=%v", msg, err)
	}
	if calls.Load() == 0 {
		t.Error("应至少上报一次")
	}

	bad, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, true)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := runPlaybookPrompt(pBad, aBad); err == nil {
		t.Error("runPlaybookPrompt 上游失败应报错")
	}
	if _, err := runCreateCanvas(pBad, aBad); err == nil {
		t.Error("runCreateCanvas 上游失败应报错")
	}
	if msg, err := runTemplateUse(pBad, aBad); err != nil || !strings.Contains(msg, "失败") {
		t.Errorf("runTemplateUse 上游失败应返回消息: %q %v", msg, err)
	}
}

func TestRunAppearance(t *testing.T) {
	srv, calls := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runAppearance(p, a)
	if err != nil || !strings.Contains(msg, "主题") {
		t.Errorf("runAppearance=%q err=%v", msg, err)
	}
	if calls.Load() < 2 {
		t.Errorf("应调用设置主题 + 上报事件，calls=%d", calls.Load())
	}

	bad, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, true)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := runAppearance(pBad, aBad); err == nil || !strings.Contains(err.Error(), "设置主题") {
		t.Errorf("runAppearance 上游失败应报错: %v", err)
	}
}

func TestExpertTaskAdvanced(t *testing.T) {
	oldGap := claimPollGap
	claimPollGap = time.Millisecond
	t.Cleanup(func() { claimPollGap = oldGap })

	const notYet = `{"code":0,"data":{"tasks":[{"task_code":"expert_x","target":1,"current":0,"accept_status":"accepted"}]}}`
	const done = `{"code":0,"data":{"tasks":[{"task_code":"expert_x","target":1,"current":1,"accept_status":"accepted"}]}}`

	newAdvancedPanel := func(t *testing.T, respond func(n int) (int, string)) (*Panel, *atomic.Int32) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := int(calls.Add(1))
			code, body := respond(n)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		p, _ := newAutoRunPanel(t, srv)
		return p, &calls
	}

	// 已达标 → 立即 true
	p, calls := newAdvancedPanel(t, func(n int) (int, string) { return http.StatusOK, done })
	if !p.expertTaskAdvanced(p.cfg.Pool.AuthByUID("u1"), "expert_x") || calls.Load() != 1 {
		t.Errorf("立即达标: calls=%d", calls.Load())
	}

	// 第一次未达标，第二次达标 → true
	p, calls = newAdvancedPanel(t, func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, notYet
		}
		return http.StatusOK, done
	})
	if !p.expertTaskAdvanced(p.cfg.Pool.AuthByUID("u1"), "expert_x") || calls.Load() != 2 {
		t.Errorf("轮询达标: calls=%d", calls.Load())
	}

	// 两次都未达标 → false
	p, calls = newAdvancedPanel(t, func(n int) (int, string) { return http.StatusOK, notYet })
	if p.expertTaskAdvanced(p.cfg.Pool.AuthByUID("u1"), "expert_x") || calls.Load() != 2 {
		t.Errorf("未达标应 false: calls=%d", calls.Load())
	}

	// 查询出错 → continue → false
	p, calls = newAdvancedPanel(t, func(n int) (int, string) { return http.StatusInternalServerError, "boom" })
	if p.expertTaskAdvanced(p.cfg.Pool.AuthByUID("u1"), "expert_x") || calls.Load() != 2 {
		t.Errorf("查询出错应 false: calls=%d", calls.Load())
	}
}
