package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// seqExpertFake 在 seqStub 基础上再加专家市场响应（供 runMiniExpert 用）。
func seqExpertFake(t *testing.T, listBodies []string, claimBody string, failReport bool, expertsJSON string) *httptest.Server {
	t.Helper()
	var listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/portal/operation-platform/market/expert/list"):
			_, _ = w.Write([]byte(expertsJSON))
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
	return srv
}

func TestRunMiniExpert(t *testing.T) {
	oldGap, oldMP, oldChat := claimPollGap, mpActionGap, mpChatEventGap
	claimPollGap, mpActionGap, mpChatEventGap = time.Millisecond, 0, -20*time.Second
	t.Cleanup(func() { claimPollGap, mpActionGap, mpChatEventGap = oldGap, oldMP, oldChat })

	const code = "Sequential_Tasks_2"
	const claimOK = `{"code":0,"data":{"credit":7,"energy":3}}`
	accepted0 := mpTaskJSON(code, "accepted", 0, 1)
	claimable1 := mpTaskJSON(code, "accepted", 1, 1)

	// 列表失败 → 报错
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	pBad, aBad := newAutoRunPanel(t, bad)
	if _, err := runMiniExpert(pBad, aBad); err == nil {
		t.Error("列表失败应报错")
	}

	// 未下发
	p, a := newAutoRunPanel(t, seqExpertFake(t, []string{`{"code":0,"data":{"tasks":[]}}`}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "mp 口径未下发") {
		t.Errorf("未下发: %q %v", msg, err)
	}

	// 已领取
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{mpTaskJSON(code, "claimed", 1, 1)}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || msg != "已领取" {
		t.Errorf("claimed: %q %v", msg, err)
	}

	// 已达标 → 直接领奖
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{claimable1}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "已领取奖励（+7c +3e）") {
		t.Errorf("已达标领奖: %q %v", msg, err)
	}

	// 专家市场为空 → 跳过（防半程态）
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{accepted0}, claimOK, false, noExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "专家市场不可用") {
		t.Errorf("空市场: %q %v", msg, err)
	}

	// 正常：accepted 0/1 → 上报 → 轮询达标 → 领奖
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{accepted0, claimable1}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "任务点亮并领取奖励（+7c +3e）") {
		t.Errorf("成功: %q %v", msg, err)
	}

	// not_accepted → accept 验证 → 上报 → 轮询达标 → 领奖
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{
		mpTaskJSON(code, "not_accepted", 0, 1),
		mpTaskJSON(code, "accepted", 0, 1),
		claimable1,
	}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "任务点亮并领取奖励（+7c +3e）") {
		t.Errorf("accept 后成功: %q %v", msg, err)
	}

	// 上报后仍未归账
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{accepted0}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "已上报但进度未归账") {
		t.Errorf("未归账: %q %v", msg, err)
	}

	// 轮询后已 claimed → 本轮已入账
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{accepted0, mpTaskJSON(code, "claimed", 1, 1)}, claimOK, false, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "本轮已入账（claimed）") {
		t.Errorf("claimed 后: %q %v", msg, err)
	}

	// 上报失败 → 中断消息
	p, a = newAutoRunPanel(t, seqExpertFake(t, []string{accepted0}, claimOK, true, oneExpertJSON))
	if msg, err := runMiniExpert(p, a); err != nil || !strings.Contains(msg, "上报 expert_actual_use 失败") {
		t.Errorf("上报失败: %q %v", msg, err)
	}
}

func TestExpertLighthouseAndValorant(t *testing.T) {
	// runExpertLighthouse：Fallback=false，任务已 accepted（跳过 accept 的 2s 等待）
	p, a := newAutoRunPanel(t, expertFake(t, []string{expertTaskJSON("Expert_lighthouse", "accepted", 0, 1)}, expertSSE, false))
	if msg, err := runExpertLighthouse(p, a); err != nil || !strings.Contains(msg, "腾讯轻量云专家") {
		t.Errorf("runExpertLighthouse: msg=%q err=%v", msg, err)
	}

	// runValorantExpert：Fallback=true，LOCAL 上报后回读已归账
	p, a = newAutoRunPanel(t, expertFake(t, []string{
		expertTaskJSON("WorkBuddy_Valorant", "accepted", 0, 1),
		expertTaskJSON("WorkBuddy_Valorant", "accepted", 1, 1),
	}, expertSSE, false))
	if msg, err := runValorantExpert(p, a); err != nil || !strings.Contains(msg, "；进度已归账") {
		t.Errorf("runValorantExpert: msg=%q err=%v", msg, err)
	}
}
