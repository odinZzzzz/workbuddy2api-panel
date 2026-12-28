package panel

import (
	"strings"
	"testing"
	"time"
)

func findAutoAllItem(out []map[string]any, code string) map[string]any {
	for _, it := range out {
		if it["task_code"] == code {
			return it
		}
	}
	return nil
}

func TestRunAutoAllCompletesAction(t *testing.T) {
	oldGap, oldPoll := reportGap, claimPollGap
	reportGap, claimPollGap = 0, time.Millisecond
	t.Cleanup(func() { reportGap, claimPollGap = oldGap, oldPoll })

	chat2 := `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":2,"accept_status":"accepted"}]}}`
	chat5 := `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"accepted"}]}}`
	// 前 5 次列表调用返回 2/5（阶段0 / mp / dynamic / before / runChat5），
	// 第 6 次起返回 5/5（taskByCodeWaiting 回读 claimable）
	srv, _ := seqStub(t, []string{chat2, chat2, chat2, chat2, chat2, chat5}, claim7JSON, false)
	p, a := newAutoRunPanel(t, srv)

	out := p.runAutoAll(a)
	item := findAutoAllItem(out, "chat_5")
	if item == nil {
		t.Fatalf("未找到 chat_5 结果项: %v", out)
	}
	if item["status"] != "done" || item["claimed"] != true {
		t.Fatalf("chat_5 应 done + claimed: %v", item)
	}
	if item["credit"].(int64) != 7 || item["energy"].(int64) != 3 {
		t.Errorf("credit/energy: %v", item)
	}
	if msg, _ := item["message"].(string); !strings.Contains(msg, "自动领奖 +7 分 +3 能") {
		t.Errorf("message=%q", msg)
	}
	if item["progress_after"] != "5/5" || item["claimable"] != true {
		t.Errorf("progress/claimable: %v", item)
	}

	// 其余动作：该账号无此任务 → skipped
	skipped := 0
	for _, it := range out {
		if it["task_code"] != "chat_5" && it["status"] == "skipped" {
			skipped++
		}
	}
	if skipped != len(autoActions)-1 {
		t.Errorf("其它动作应全部 skipped: %d want %d", skipped, len(autoActions)-1)
	}
}

func TestRunAutoAllSkipsClaimedAction(t *testing.T) {
	oldGap, oldPoll := reportGap, claimPollGap
	reportGap, claimPollGap = 0, time.Millisecond
	t.Cleanup(func() { reportGap, claimPollGap = oldGap, oldPoll })

	claimed := `{"code":0,"data":{"tasks":[{"task_code":"chat_5","target":5,"current":5,"accept_status":"claimed"}]}}`
	srv, _ := seqStub(t, []string{claimed}, claim7JSON, false)
	p, a := newAutoRunPanel(t, srv)

	out := p.runAutoAll(a)
	item := findAutoAllItem(out, "chat_5")
	if item == nil || item["status"] != "skipped" {
		t.Fatalf("已领取的 chat_5 应 skipped: %v", item)
	}
	if msg, _ := item["message"].(string); !strings.Contains(msg, "已完成") {
		t.Errorf("message=%q", msg)
	}
}
