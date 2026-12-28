package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

const claim7JSON = `{"code":0,"data":{"credit":7,"energy":3}}`

func TestSequentialWrappers(t *testing.T) {
	oldGap, oldMP := claimPollGap, mpActionGap
	claimPollGap, mpActionGap = time.Millisecond, 0
	t.Cleanup(func() { claimPollGap, mpActionGap = oldGap, oldMP })

	// runMPMiniChatTask 的 4 个薄包装：已领取即可早返回
	mpCases := []struct {
		code string
		fn   func(*Panel, *auth.Auth) (string, error)
	}{
		{"school_season", runSchoolSeason},
		{"Sequential_Tasks_1", runSequentialChat},
		{"Sequential_Tasks_3", runSequentialChat5},
		{"Sequential_Tasks_6", runSequentialChat10},
	}
	for _, c := range mpCases {
		srv, _ := seqStub(t, []string{mpTaskJSON(c.code, "claimed", 1, 1)}, claim7JSON, false)
		p, a := newAutoRunPanel(t, srv)
		if msg, err := c.fn(p, a); err != nil || msg != "已领取" {
			t.Errorf("%s: msg=%q err=%v", c.code, msg, err)
		}
	}

	// runSequentialEventTask 的事件链包装：初始已接受未达标 → primary 上报 →
	// 轮询首次未达 → fallback（如有）→ 轮询达标 → 领奖
	seqCases := []struct {
		code string
		fn   func(*Panel, *auth.Auth) (string, error)
	}{
		{"Sequential_Tasks_4", runSequentialAutomation},
		{"Sequential_Tasks_5", runSequentialModelChat},
		{"Sequential_Tasks_7", runSequentialPlaybook},
	}
	for _, c := range seqCases {
		srv, _ := seqStub(t, []string{
			mpTaskJSON(c.code, "accepted", 0, 1),
			mpTaskJSON(c.code, "accepted", 0, 1),
			mpTaskJSON(c.code, "accepted", 1, 1),
		}, claim7JSON, false)
		p, a := newAutoRunPanel(t, srv)
		msg, err := c.fn(p, a)
		if err != nil || !strings.Contains(msg, "任务点亮并领取奖励（+7c +3e）") {
			t.Errorf("%s: msg=%q err=%v", c.code, msg, err)
		}
	}
}

func TestAccountTaskAuto(t *testing.T) {
	oldGap, oldPoll := reportGap, claimPollGap
	reportGap, claimPollGap = 0, time.Millisecond
	t.Cleanup(func() { reportGap, claimPollGap = oldGap, oldPoll })

	const chat2of5 = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":2,"accept_status":"accepted"}]}}`
	const chat5of5 = `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`
	const claimOK = `{"code":0,"data":{"credit":5,"energy":2}}`

	// 成功路径：before 2/5 → runChat5 补 3 条 → 回读 5/5 claimable → 自动领奖
	okSrv, _ := seqStub(t, []string{chat2of5, chat2of5, chat5of5}, claimOK, false)
	p, _ := newAutoRunPanel(t, okSrv)

	if rec := callWithUID(p.accountTaskAuto, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing uid → %d", rec.Code)
	}
	if rec := callWithUID(p.accountTaskAuto, "u1"); rec.Code != http.StatusBadRequest {
		t.Errorf("空 body 应 400，got %d", rec.Code)
	}
	if !p.tryLockAccount("u1") {
		t.Fatal("应能获取账号锁")
	}
	if rec := callWithUIDBody(p.accountTaskAuto, "u1", `{"task_code":"chat_5"}`); rec.Code != http.StatusConflict {
		t.Errorf("已锁应 409，got %d", rec.Code)
	}
	p.unlockAccount("u1")

	rec := callWithUIDBody(p.accountTaskAuto, "u1", `{"task_code":"chat_5"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("accountTaskAuto: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["claimed"] != true || m["credit"].(float64) != 5 || m["energy"].(float64) != 2 {
		t.Errorf("应自动领奖 5/2: %v", m)
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "已自动领奖") {
		t.Errorf("message=%q", msg)
	}

	// 任务列表失败 → 502
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	pBad, _ := newAutoRunPanel(t, bad)
	if rec := callWithUIDBody(pBad.accountTaskAuto, "u1", `{"task_code":"chat_5"}`); rec.Code != http.StatusBadGateway {
		t.Errorf("列表失败应 502，got %d", rec.Code)
	}

	// 任务不存在 → 404
	srvNone, _ := seqStub(t, []string{`{"code":0,"data":{"tasks":[]}}`}, claimOK, false)
	pNone, _ := newAutoRunPanel(t, srvNone)
	if rec := callWithUIDBody(pNone.accountTaskAuto, "u1", `{"task_code":"chat_5"}`); rec.Code != http.StatusNotFound {
		t.Errorf("无此任务应 404，got %d", rec.Code)
	}

	// 无自动动作 → 501
	manual := `{"code":0,"data":{"tasks":[{"task_code":"unknown_manual_task","target":1,"current":0,"accept_status":"not_accepted"}]}}`
	srvManual, _ := seqStub(t, []string{manual}, claimOK, false)
	pManual, _ := newAutoRunPanel(t, srvManual)
	if rec := callWithUIDBody(pManual.accountTaskAuto, "u1", `{"task_code":"unknown_manual_task"}`); rec.Code != http.StatusNotImplemented {
		t.Errorf("无自动动作应 501，got %d", rec.Code)
	}

	// 已领取 → 200 skipped
	claimed := `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"claimed"}]}}`
	srvClaimed, _ := seqStub(t, []string{claimed}, claimOK, false)
	pClaimed, _ := newAutoRunPanel(t, srvClaimed)
	rec = callWithUIDBody(pClaimed.accountTaskAuto, "u1", `{"task_code":"chat_5"}`)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["skipped"] != true {
		t.Errorf("已领取应 skipped: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRunAutoAllSkipsMissingAndAccepts(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })

	// 空任务列表 → 所有静态动作都 skipped
	srv, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, a := newAutoRunPanel(t, srv)
	out := p.runAutoAll(a)
	if len(out) != len(autoActions) {
		t.Fatalf("out=%d want %d", len(out), len(autoActions))
	}
	for _, it := range out {
		if it["status"] != "skipped" {
			t.Errorf("空列表应全部 skipped: %v", it)
			break
		}
	}

	// 有未接受任务 → 阶段 0 批量接受（默认 + mp）
	tasks := `{"code":0,"data":{"tasks":[{"task_code":"other_task","target":1,"current":0,"accept_status":"not_accepted"}]}}`
	srv2, _ := autoRunFake(t, tasks, false)
	p2, a2 := newAutoRunPanel(t, srv2)
	out2 := p2.runAutoAll(a2)
	if len(out2) != len(autoActions)+2 {
		t.Fatalf("out=%d want %d（批量接受 2 项 + 静态动作）", len(out2), len(autoActions)+2)
	}
	if out2[0]["task_code"] != "(批量接受)" || out2[0]["status"] != "done" {
		t.Errorf("默认批量接受项: %v", out2[0])
	}
	if out2[1]["task_code"] != "(批量接受-mp)" || out2[1]["status"] != "done" {
		t.Errorf("mp 批量接受项: %v", out2[1])
	}
}

func TestAccountTaskAutoAll(t *testing.T) {
	srv, _ := autoRunFake(t, `{"code":0,"data":{"tasks":[]}}`, false)
	p, _ := newAutoRunPanel(t, srv)

	if rec := callWithUID(p.accountTaskAutoAll, "missing"); rec.Code != http.StatusNotFound {
		t.Errorf("missing uid → %d", rec.Code)
	}
	if !p.tryLockAccount("u1") {
		t.Fatal("应能获取账号锁")
	}
	if rec := callWithUID(p.accountTaskAutoAll, "u1"); rec.Code != http.StatusConflict {
		t.Errorf("已锁应 409，got %d", rec.Code)
	}
	p.unlockAccount("u1")

	rec := callWithUID(p.accountTaskAutoAll, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("accountTaskAutoAll: %d %s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["ok"] != true {
		t.Errorf("ok=%v", m["ok"])
	}
	results, _ := m["results"].([]any)
	if len(results) != len(autoActions) {
		t.Errorf("results=%d want %d", len(results), len(autoActions))
	}
}
