package qqbot

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgendaLessAndPrompt(t *testing.T) {
	// Due 都存在时按 Due 升序
	if !agendaLess(AgendaItem{Due: "2026-01-01"}, AgendaItem{Due: "2026-01-02"}) {
		t.Error("Due 较早的应排前")
	}
	if agendaLess(AgendaItem{Due: "2026-01-02"}, AgendaItem{Due: "2026-01-01"}) {
		t.Error("Due 较晚的不应排前")
	}
	// 有 Due 优先于无 Due（用 CreatedAt 无关）
	if !agendaLess(AgendaItem{Due: "2026-01-01"}, AgendaItem{CreatedAt: "2020-01-01"}) {
		t.Error("有 Due 的应排前")
	}
	// 都没有 Due → 按 CreatedAt
	if !agendaLess(AgendaItem{CreatedAt: "2026-01-01"}, AgendaItem{CreatedAt: "2026-01-02"}) {
		t.Error("CreatedAt 较早的应排前")
	}
	if agendaLess(AgendaItem{CreatedAt: "2026-01-02"}, AgendaItem{CreatedAt: "2026-01-01"}) {
		t.Error("CreatedAt 较晚的不应排前")
	}

	it := AgendaItem{Goal: "查资料", Tried: []string{"a: 试过一种"}, Blocker: "无权限", NextHint: "换来源"}
	p := it.Prompt()
	for _, want := range []string{"【上轮没做完，接着做】", "目标：查资料", "已经试过：", "- a: 试过一种", "卡在：无权限", "下一步线索：换来源", "remember_solution"} {
		if !strings.Contains(p, want) {
			t.Errorf("Prompt 缺 %q:\n%s", want, p)
		}
	}
	// 无 Tried/Blocker/NextHint 时不留这些行
	p2 := AgendaItem{Goal: "g"}.Prompt()
	if strings.Contains(p2, "已经试过") || strings.Contains(p2, "卡在：") || strings.Contains(p2, "下一步线索") {
		t.Errorf("空字段不应输出: %s", p2)
	}
}

func TestIsBareImageName(t *testing.T) {
	cases := map[string]bool{
		"a.png": true, "a.JPG": true, "a.webp": true, "a.bmp": true,
		"": false, "a.txt": false, "https://x/a.png": false, "dir/a.png": false,
		`a\b.png`: false, "data:image/png;base64,xx": false,
	}
	for in, want := range cases {
		if got := isBareImageName(in); got != want {
			t.Errorf("isBareImageName(%q)=%v want %v", in, got, want)
		}
	}
}

func TestMessagesHaveImages(t *testing.T) {
	if messagesHaveImages(nil) {
		t.Error("nil 应 false")
	}
	if messagesHaveImages([]chatMsg{{Content: "hi"}}) {
		t.Error("无图片应 false")
	}
	if !messagesHaveImages([]chatMsg{{Content: "x"}, {ImageURLs: []string{"a.png"}}}) {
		t.Error("有图片应 true")
	}
}

func TestFreshGatewayConversation(t *testing.T) {
	a, err := freshGatewayConversation()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := freshGatewayConversation()
	if len(a) != 36 || a == b {
		t.Errorf("uuid 形态/唯一性: %q %q", a, b)
	}
	parts := strings.Split(a, "-")
	if len(parts) != 5 || len(parts[2]) != 4 || parts[2][0] != '4' {
		t.Errorf("应为 uuid v4 形态: %q", a)
	}
}

func TestArchiveStartDisabled(t *testing.T) {
	done := make(chan struct{})
	go func() { (&Archive{}).Start(0); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("interval<=0 应立即返回")
	}
	done2 := make(chan struct{})
	go func() { (&Archive{}).Start(time.Second); close(done2) }()
	select {
	case <-done2:
	case <-time.After(time.Second):
		t.Fatal("api 为空应立即返回")
	}
}

func TestBridgeArchiveGetter(t *testing.T) {
	if (&Bridge{}).Archive() != nil {
		t.Error("零值 Bridge 的 archive 应为 nil")
	}
}

func TestAdminScoreHandlers(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "qqbot.log")
	outPath := filepath.Join(dir, "scores.jsonl")
	content := `{"conversation":"group:1","message_id":-42,"user":"42","in":"圈九个点","out":"你先说说最想守哪个。"}` + "\n"
	if err := os.WriteFile(logPath+".accepted.jsonl", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"h\":5,\"r\":4,\"p\":5,\"v\":3,\"c\":4,\"note\":\"x\"}"}}]}`))
	})
	cfg.ScoreLogFile = logPath
	cfg.ScoreOutput = outPath
	cfg.ScoreBatch = 5
	b := New(cfg)

	// adminScoreRun → 200 JSON（含 scored）
	rec := httptest.NewRecorder()
	b.adminScoreRun(rec, httptest.NewRequest(http.MethodPost, "/admin/api/score/run?n=5", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "scored") {
		t.Errorf("adminScoreRun: %d %s", rec.Code, rec.Body.String())
	}

	// adminScoreTrend → 200 JSON（含 days）
	rec = httptest.NewRecorder()
	b.adminScoreTrend(rec, httptest.NewRequest(http.MethodGet, "/admin/api/score/trend?days=7", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "days") {
		t.Errorf("adminScoreTrend: %d %s", rec.Code, rec.Body.String())
	}
}
