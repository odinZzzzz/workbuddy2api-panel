package panel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const expertSSE = "data: {\"id\":\"cmb-0123456789abcdef0123456789abcdef\",\"choices\":[{\"delta\":{\"content\":\"2\"}}]}\n\ndata: [DONE]\n\n"

func expertTaskJSON(code, status string, current, target int64) string {
	return fmt.Sprintf(`{"code":0,"data":{"tasks":[{"task_code":%q,"target":%d,"current":%d,"accept_status":%q}]}}`, code, target, current, status)
}

// expertFake 假上游：专家市场空列表、chat SSE 带 requestId、任务列表按次数返回 listBodies。
func expertFake(t *testing.T, listBodies []string, chatSSE string, failReport bool) *httptest.Server {
	t.Helper()
	var listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/portal/operation-platform/market/expert/list"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"experts":[]}}`))
		case strings.HasSuffix(r.URL.Path, "/v2/chat/completions"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(chatSSE))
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
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunExpertExperience(t *testing.T) {
	oldGap, oldPoll := reportGap, claimPollGap
	reportGap, claimPollGap = 0, time.Millisecond
	t.Cleanup(func() { reportGap, claimPollGap = oldGap, oldPoll })

	const code = "expert_auto"
	accepted0 := expertTaskJSON(code, "accepted", 0, 1)
	claimable1 := expertTaskJSON(code, "accepted", 1, 1)
	spec := expertSpec{TaskCode: code, ExpertID: "ex_abc", Name: "测试专家", Version: "1.0.0"}

	// 基础路径（Fallback=false）：召唤链 + 真实对话 + 使用事件
	p, a := newAutoRunPanel(t, expertFake(t, []string{accepted0}, expertSSE, false))
	msg, err := p.runExpertExperience(a, spec)
	if err != nil || !strings.Contains(msg, "「测试专家」召唤+使用链") {
		t.Errorf("基础路径: msg=%q err=%v", msg, err)
	}

	// Fallback=true 且立即归账 → 不再补 craft
	fb := spec
	fb.Fallback = true
	p, a = newAutoRunPanel(t, expertFake(t, []string{accepted0, claimable1}, expertSSE, false))
	msg, err = p.runExpertExperience(a, fb)
	if err != nil || !strings.Contains(msg, "；进度已归账") {
		t.Errorf("已归账: msg=%q err=%v", msg, err)
	}

	// Fallback=true，LOCAL 未归账 → 补 craft → 仍不归账
	p, a = newAutoRunPanel(t, expertFake(t, []string{accepted0}, expertSSE, false))
	msg, err = p.runExpertExperience(a, fb)
	if err != nil || !strings.Contains(msg, "已补 craft 变体") || !strings.Contains(msg, "进度仍未动") {
		t.Errorf("补 craft 仍未动: msg=%q err=%v", msg, err)
	}

	// Fallback=true，补 craft 后归账 → 提示已归账
	p, a = newAutoRunPanel(t, expertFake(t, []string{accepted0, accepted0, accepted0, claimable1}, expertSSE, false))
	msg, err = p.runExpertExperience(a, fb)
	if err != nil || !strings.Contains(msg, "已补 craft 变体，进度已归账") {
		t.Errorf("补 craft 后归账: msg=%q err=%v", msg, err)
	}

	// 召唤链上报失败 → 错误
	p, a = newAutoRunPanel(t, expertFake(t, []string{accepted0}, expertSSE, true))
	if _, err := p.runExpertExperience(a, spec); err == nil || !strings.Contains(err.Error(), "召唤链") {
		t.Errorf("召唤链失败应报错: %v", err)
	}

	// SSE 无合法 id → 真实对话失败
	p, a = newAutoRunPanel(t, expertFake(t, []string{accepted0}, "data: {\"choices\":[]}\n\n", false))
	if _, err := p.runExpertExperience(a, spec); err == nil || !strings.Contains(err.Error(), "真实对话") {
		t.Errorf("对话失败应报错: %v", err)
	}
}

func TestAcceptExpertTask(t *testing.T) {
	const code = "expert_auto"

	// not_accepted → accept → 回读 accepted → nil（含 expertAcceptGap 2s）
	p, a := newAutoRunPanel(t, expertFake(t, []string{
		expertTaskJSON(code, "not_accepted", 0, 0),
		expertTaskJSON(code, "accepted", 0, 1),
	}, expertSSE, false))
	if err := p.acceptExpertTask(a, code); err != nil {
		t.Errorf("accept 成功应 nil: %v", err)
	}

	// 回读仍 not_accepted → 报错
	p, a = newAutoRunPanel(t, expertFake(t, []string{expertTaskJSON(code, "not_accepted", 0, 0)}, expertSSE, false))
	if err := p.acceptExpertTask(a, code); err == nil || !strings.Contains(err.Error(), "accept 未登记生效") {
		t.Errorf("未生效应报错: %v", err)
	}

	// accept 请求失败 → 报错（无 sleep）
	badAccept := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks/accept") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(expertTaskJSON(code, "not_accepted", 0, 0)))
	}))
	t.Cleanup(badAccept.Close)
	p, a = newAutoRunPanel(t, badAccept)
	if err := p.acceptExpertTask(a, code); err == nil || !strings.Contains(err.Error(), "accept:") {
		t.Errorf("accept 失败应报错: %v", err)
	}
}
