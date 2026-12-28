package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// expertBatchFake：专家市场返回给定专家列表，chat SSE 正常，/v2/report 可失败。
func expertBatchFake(t *testing.T, expertsJSON, chatSSE string, failReport bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/portal/operation-platform/market/expert/list"):
			_, _ = w.Write([]byte(expertsJSON))
		case strings.HasSuffix(r.URL.Path, "/v2/chat/completions"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(chatSSE))
		case strings.HasSuffix(r.URL.Path, "/v2/report"):
			if failReport {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const oneExpertJSON = `{"code":0,"data":{"experts":[{"expert_id":"ex_one","expert_type":"agent","display_name_zh":"专家一","profession_zh":"职业","version":"1.0.0","categories":[]}]}}`
const noExpertJSON = `{"code":0,"data":{"experts":[]}}`

func TestRunSkillFresh(t *testing.T) {
	srv := expertBatchFake(t, oneExpertJSON, expertSSE, false)
	p, a := newAutoRunPanel(t, srv)
	if msg, err := runSkillFresh(p, a); err != nil || !strings.Contains(msg, "skill_info") {
		t.Errorf("runSkillFresh=%q err=%v", msg, err)
	}

	// 对话失败（SSE 无合法 id）
	pBad, aBad := newAutoRunPanel(t, expertBatchFake(t, oneExpertJSON, "data: {}\n\n", false))
	if _, err := runSkillFresh(pBad, aBad); err == nil || !strings.Contains(err.Error(), "真实对话") {
		t.Errorf("对话失败应报错: %v", err)
	}

	// 事件上报失败
	pRep, aRep := newAutoRunPanel(t, expertBatchFake(t, oneExpertJSON, expertSSE, true))
	if _, err := runSkillFresh(pRep, aRep); err == nil || !strings.Contains(err.Error(), "skill_info") {
		t.Errorf("上报失败应报错: %v", err)
	}
}

func TestRunSkillShare(t *testing.T) {
	const code = "skill_share"
	tasks := func(status string, current, target int64) string {
		return `{"code":0,"data":{"tasks":[{"task_code":"` + code + `","target":` + itoa(target) + `,"current":` + itoa(current) + `,"accept_status":"` + status + `"}]}}`
	}

	// 正常：accepted → 上报分享埋点链
	p, a := newAutoRunPanel(t, expertFake(t, []string{tasks("accepted", 0, 1)}, expertSSE, false))
	if msg, err := runSkillShare(p, a); err != nil || !strings.Contains(msg, "分享埋点链") {
		t.Errorf("runSkillShare=%q err=%v", msg, err)
	}

	// 已领取
	p, a = newAutoRunPanel(t, expertFake(t, []string{tasks("claimed", 1, 1)}, expertSSE, false))
	if msg, err := runSkillShare(p, a); err != nil || msg != "已领取" {
		t.Errorf("claimed: %q %v", msg, err)
	}

	// 未下发
	p, a = newAutoRunPanel(t, expertFake(t, []string{`{"code":0,"data":{"tasks":[]}}`}, expertSSE, false))
	if msg, err := runSkillShare(p, a); err != nil || !strings.Contains(msg, "上游未下发该任务") {
		t.Errorf("未下发: %q %v", msg, err)
	}

	// 上报失败
	p, a = newAutoRunPanel(t, expertFake(t, []string{tasks("accepted", 0, 1)}, expertSSE, true))
	if _, err := runSkillShare(p, a); err == nil || !strings.Contains(err.Error(), "分享埋点上报") {
		t.Errorf("上报失败应报错: %v", err)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func TestRunExpertBatchAndWrappers(t *testing.T) {
	// 1 个专家、count=1 → 循环一次即止（len(experts)-1==0，无 expertSummonGap sleep）
	srv := expertBatchFake(t, oneExpertJSON, expertSSE, false)
	p, a := newAutoRunPanel(t, srv)
	msg, err := runExpertBatch(p, a, "agent", 1)
	if err != nil || !strings.Contains(msg, "已对 1 位真实专家完成召唤+使用链（类型 agent）") {
		t.Errorf("runExpertBatch=%q err=%v", msg, err)
	}
	if msg, err := runExpertUse(p, a); err != nil || !strings.Contains(msg, "类型 agent") {
		t.Errorf("runExpertUse=%q err=%v", msg, err)
	}
	if msg, err := runExpertTeamUse(p, a); err != nil || !strings.Contains(msg, "类型 team") {
		t.Errorf("runExpertTeamUse=%q err=%v", msg, err)
	}

	// 市场列表为空 → 报错
	pEmpty, aEmpty := newAutoRunPanel(t, expertBatchFake(t, noExpertJSON, expertSSE, false))
	if _, err := runExpertUse(pEmpty, aEmpty); err == nil || !strings.Contains(err.Error(), "专家市场列表为空") {
		t.Errorf("空市场应报错: %v", err)
	}

	// 市场列表接口失败 → 报错
	badList := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(badList.Close)
	pBad, aBad := newAutoRunPanel(t, badList)
	if _, err := runExpertBatch(pBad, aBad, "agent", 1); err == nil || !strings.Contains(err.Error(), "拉取专家列表") {
		t.Errorf("列表失败应报错: %v", err)
	}

	// 上报失败 → 继续循环，最终 ok=0（不返回 error）
	pRep, aRep := newAutoRunPanel(t, expertBatchFake(t, oneExpertJSON, expertSSE, true))
	if msg, err := runExpertBatch(pRep, aRep, "agent", 1); err != nil || !strings.Contains(msg, "已对 0 位") {
		t.Errorf("上报失败: %q %v", msg, err)
	}
}
