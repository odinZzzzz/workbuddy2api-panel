package qqbot

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func readScoreRows(t *testing.T, path string) []scoreRow {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []scoreRow
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r scoreRow
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			rows = append(rows, r)
		}
	}
	return rows
}

func TestCollectReplyPairs(t *testing.T) {
	lines := []string{
		"2026/11/29 08:00:00 [qqbot] event type=group group=1 user=3316131480 at=false len=6",
		`2026/11/29 08:00:00 [qqbot] raw message: [{"data":{"text":"圈九个点"},"type":"text"}]`,
		`{"conversation":"group:1","message_id":-10,"user":"3316131480","in":"圈九个点","out":"你先说说最想守哪个。"}`,
		"2026/11/29 08:01:00 [qqbot] event type=private group=0 user=941628696 at=false len=2",
		`2026/11/29 08:01:00 [qqbot] raw message: [{"data":{"text":"在吗"},"type":"text"}]`,
		"2026/11/29 08:01:01 [qqbot] chat failed key=private:941628696 user=x: boom",
	}
	pairs := collectReplyPairs(lines, 0)
	if len(pairs) != 1 {
		t.Fatalf("只应取到已发出的回复，得到 %d: %#v", len(pairs), pairs)
	}
	if pairs[0].User != "3316131480" || pairs[0].Out == "" {
		t.Fatalf("配对错误: %#v", pairs[0])
	}
	if got := collectReplyPairs(lines, 1); len(got) != 1 {
		t.Fatalf("limit 生效错误")
	}
}

// 自测消息必须排除：否则"只回复：在线"这类指令式应答会把文风基线整体拉低。
func TestCollectReplyPairsSkipsSelfTests(t *testing.T) {
	lines := []string{
		"2026/11/29 09:00:00 [qqbot] event type=private group=0 user=941628696 at=false len=10",
		`2026/11/29 09:00:00 [qqbot] raw message: [{"data":{"text":"只回复：在线"},"type":"text"}]`,
		`{"conversation":"private:941628696","message_id":-11,"user":"941628696","in":"只回复：在线","out":"在线。"}`,
		"2026/11/29 09:01:00 [qqbot] event type=group group=1 user=42 at=false len=6",
		`2026/11/29 09:01:00 [qqbot] raw message: [{"data":{"text":"圈九个点，这是打算承包整张图"},"type":"text"}]`,
		`{"conversation":"group:1","message_id":-12,"user":"42","in":"圈九个点","out":"圈吧。"}`,
	}
	pairs := collectReplyPairs(lines, 0)
	if len(pairs) != 1 {
		t.Fatalf("应只剩 1 条真实对话，得到 %d: %#v", len(pairs), pairs)
	}
	if pairs[0].User != "42" {
		t.Fatalf("留下的是自测样本: %#v", pairs[0])
	}
}

func TestScoreTotalWeighting(t *testing.T) {
	if got := scoreTotal(5, 5, 5, 5, 5); got != 100 {
		t.Fatalf("满分应 100，得到 %d", got)
	}
	if got := scoreTotal(0, 0, 0, 0, 0); got != 0 {
		t.Fatalf("零分应 0，得到 %d", got)
	}
	// 相关性权重大于接话：同样掉 3 分，R 掉得更狠。
	if scoreTotal(5, 2, 5, 5, 5) >= scoreTotal(5, 5, 5, 5, 2) {
		t.Fatal("相关性权重应高于接话权重")
	}
	if got := scoreTotal(9, -1, 4, 4, 4); got < 0 || got > 100 {
		t.Fatalf("越界分数应被夹住，得到 %d", got)
	}
}

func TestRunReplyScoringWritesAndDedupes(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "qqbot.log")
	outPath := filepath.Join(dir, "scores.jsonl")
	content := `{"conversation":"group:1","message_id":-42,"user":"42","in":"圈九个点","out":"你先说说最想守哪个。"}` + "\n"
	if err := os.WriteFile(logPath+".accepted.jsonl", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"h\":5,\"r\":4,\"p\":5,\"v\":3,\"c\":4,\"note\":\"有钩子\"}"}}]}`))
	})
	cfg.ScoreLogFile = logPath
	cfg.ScoreOutput = outPath
	cfg.ScoreBatch = 5
	b := New(cfg)

	first, err := b.RunReplyScoring(0)
	if err != nil {
		t.Fatal(err)
	}
	if first["scored"] != 1 {
		t.Fatalf("首轮应评 1 条，得到 %#v", first)
	}
	rows := readScoreRows(t, outPath)
	if len(rows) != 1 || rows[0].Total != scoreTotal(5, 4, 5, 3, 4) {
		t.Fatalf("落盘内容不对: %#v", rows)
	}
	// 再跑一次：同一对已评过，不能重复花钱。
	second, err := b.RunReplyScoring(0)
	if err != nil {
		t.Fatal(err)
	}
	if second["scored"] != 0 || second["skipped"] != 1 {
		t.Fatalf("去重失效: %#v", second)
	}
	trend := b.scoringTrend(7)
	days, _ := trend["days"].([]map[string]any)
	if len(days) != 1 || days[0]["count"] != 1 {
		t.Fatalf("趋势聚合不对: %#v", trend)
	}
}

func TestJudgeReplyRejectsNonJSON(t *testing.T) {
	cfg, _ := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"我觉得还行"}}]}`))
	})
	b := New(cfg)
	if _, err := b.judgeReply(replyPair{User: "1", In: "x", Out: "y"}); err == nil {
		t.Fatal("非 JSON 判分应报错而不是写 0 分")
	}
}
