package qqbot

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const sampleSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 256 256">
  <rect x="0" y="0" width="256" height="256" fill="#1b2330"/>
  <circle cx="128" cy="110" r="70" fill="#4a7bd6"/>
  <circle cx="100" cy="95" r="12" fill="#fff"/>
  <circle cx="156" cy="95" r="12" fill="#fff"/>
  <path d="M90 150 Q128 180 166 150" stroke="#fff" stroke-width="8" fill="none"/>
</svg>`

// SVG → PNG：产物必须是合法 PNG（QQ 不收 SVG，必须光栅化）。
func TestRenderSVG(t *testing.T) {
	out, err := RenderSVG(sampleSVG, 128)
	if err != nil {
		t.Fatalf("RenderSVG: %v", err)
	}
	if len(out) < 100 {
		t.Fatalf("PNG 太小: %d 字节", len(out))
	}
	if !bytes.HasPrefix(out, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("不是 PNG: % x", out[:8])
	}
}

// 异常输入要报错而不是 panic/挂死。
func TestRenderSVGGuards(t *testing.T) {
	if _, err := RenderSVG("", 128); err == nil {
		t.Error("空 SVG 应报错")
	}
	if _, err := RenderSVG("not svg", 128); err == nil {
		t.Error("非 SVG 应报错")
	}
	if _, err := RenderSVG("<svg>"+strings.Repeat("x", maxSVGBytes)+"</svg>", 128); err == nil {
		t.Error("超大 SVG 应报错")
	}
	// 畸形但带 <svg> 的输入：不能 panic
	if _, err := RenderSVG("<svg><path d=\"M0 0 L", 128); err == nil {
		t.Log("畸形 SVG 被接受了（渲染库容错），不算失败")
	}
	// 超大画布要被夹紧
	out, err := RenderSVG(sampleSVG, 4000)
	if err != nil {
		t.Fatalf("夹紧后应能渲染: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("空结果")
	}
}

// 未知工具要报错（白名单之外一律不执行）。
func TestToolUnknown(t *testing.T) {
	b := New(Default())
	tools := b.buildTools()
	_, err := tools.exec(toolContext{ev: &Event{}, b: b}, ToolCall{
		Function: struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{Name: "rm_rf", Arguments: "{}"},
	})
	if err == nil {
		t.Fatal("未知工具应报错")
	}
}

// 工具循环：第一轮返回 tool_calls，第二轮返回正文 → 最终答案取正文。
func TestChatToolLoop(t *testing.T) {
	var mu sync.Mutex
	round := 0
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		round++
		cur := round
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if cur == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[
				{"id":"c1","type":"function","function":{"name":"remember_note","arguments":"{\"note\":\"他喜欢鲸鱼娘\"}"}}]}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"记住了，蠢货。"}}]}`)
	}))
	defer gw.Close()

	cfg := Default()
	cfg.GatewayBase = gw.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	b := New(cfg)
	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	ans, err := b.chat("private:941628696", ev, "记住我喜欢鲸鱼娘", "记住我喜欢鲸鱼娘", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if !strings.Contains(ans, "记住了") {
		t.Errorf("最终答案应取第二轮正文，得到 %q", ans)
	}
	// 工具副作用：笔记进了记忆
	if u, ok := b.mem.Lookup(941628696); !ok || len(u.Notes) == 0 {
		t.Errorf("remember_note 应写入记忆: %+v", u)
	}
	if round < 2 {
		t.Errorf("应发生至少两轮请求，实际 %d", round)
	}
}

// ==================== 每个工具的回归测试 ====================
//
// 约定（见项目 AGENTS.md）：**新增或修改工具必须同时补用例**，
// 且 `go test ./internal/qqbot/` 全绿才算改完。
//
// 分层：①注册完整性（漏注册=模型永远调不到，静默失效最难发现）
//       ②schema 合法性（描述过长撑爆 prompt 预算）
//       ③逐个工具可执行（httptest 假 OneBot，发送类工具也能真跑）

// wantTools 全部工具。新增工具时**必须**同步这里。
var wantTools = []string{
	"self_diagnose",
	"add_gunsmith_code", "chart_events", "chart_market", "chart_password", "daily_password",
	"douyin_hot", "douyin_read", "draw_chart", "rewrite_self", "run_shell", "web_search", "remember_solution", "draw_sticker", "get_sticker_template", "gunsmith_card_list", "gunsmith_code",
	"list_sticker_templates", "market", "official_news", "poke_user", "recall_user",
	"remember_note", "search_history", "send_face", "send_pet", "send_sticker", "send_voice",
	"plugin_list", "plugin_write", "plugin_delete", "plugin_reload", "restart_self", "deepseek_code",
}

// newToolTestBridge 造一个能跑工具的 Bridge：
// OneBot 指向 httptest 假服务（send/poke 不会真发 QQ），kb/sticker 用临时目录，kkrb 关闭。
func newToolTestBridge(t *testing.T) *Bridge {
	t.Helper()
	return newToolTestBridgeWith(t, nil)
}

// newToolTestBridgeWith 同 newToolTestBridge，但允许在 New 之前改配置
// （cfg() 返回副本，构造后改不了）。
func newToolTestBridgeWith(t *testing.T, tweak func(*Config)) *Bridge {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok","retcode":0,"data":{"message_id":1}}`)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	cfg := Default()
	cfg.OneBotAPI = srv.URL
	cfg.KkrbEnabled = false // 网络类工具只测"关闭"分支
	cfg.KBDir = filepath.Join(dir, "kb")
	cfg.KBEnabled = true
	cfg.StickerDir = filepath.Join(dir, "stickers")
	cfg.MemoryFile = "" // 纯内存
	// 归档路径必须指到临时目录：Default() 里是 data/archive.jsonl（相对路径），
	// 不覆盖的话测试会读写工作目录的真实文件，还会在测试之间串数据。
	cfg.ArchivePath = filepath.Join(dir, "archive.jsonl")
	cfg.ProfileEnabled = false
	cfg.ChartFont = testFontPath()
	_ = os.MkdirAll(cfg.KBDir, 0o755)
	_ = os.MkdirAll(cfg.StickerDir, 0o755)
	if tweak != nil {
		tweak(&cfg)
	}
	return New(cfg)
}

// testFontPath 找能渲染中文的字体（本地 Windows / 服务器都能跑）。
func testFontPath() string {
	for _, p := range []string{`C:\Windows\Fonts\simhei.ttf`, "/usr/share/fonts/chinese/simhei.ttf"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// resetKBCache 清掉 kb 目录缓存。
//
// 必须清：loadKBDir 按「目录 mtime」判缓存，而 Windows 目录 mtime 精度有限，
// 同一秒内写完文件再读可能 mtime 没变 → 命中旧缓存 → 测试偶发失败（踩过）。
func resetKBCache() {
	kbDirCache.mu.Lock()
	kbDirCache.dir = ""
	kbDirCache.mu.Unlock()
}

func callTool(t *testing.T, b *Bridge, ev *Event, name string, args map[string]any) (string, error) {
	t.Helper()
	raw := "{}"
	if args != nil {
		bts, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("参数序列化失败: %v", err)
		}
		raw = string(bts)
	}
	call := ToolCall{}
	call.Function.Name = name
	call.Function.Arguments = raw
	return b.buildTools().exec(toolContext{ev: ev, b: b}, call)
}

func TestToolRegistryComplete(t *testing.T) {
	b := newToolTestBridge(t)
	reg := b.buildTools()
	got := map[string]bool{}
	for _, d := range reg.defs {
		got[d.Function.Name] = true
	}
	for _, w := range wantTools {
		if !got[w] {
			t.Errorf("工具 %q 没注册（模型永远调不到）", w)
		}
	}
	if len(reg.defs) != len(wantTools) {
		t.Errorf("注册了 %d 个工具，wantTools 列了 %d 个 —— 增删工具请同步列表", len(reg.defs), len(wantTools))
	}
	for _, d := range reg.defs {
		if _, ok := reg.execs[d.Function.Name]; !ok {
			t.Errorf("工具 %q 有 schema 但没有 exec 函数", d.Function.Name)
		}
	}
}

func TestToolSchemasValid(t *testing.T) {
	b := newToolTestBridge(t)
	for _, d := range b.buildTools().defs {
		name := d.Function.Name
		if strings.TrimSpace(d.Function.Description) == "" {
			t.Errorf("%s: 描述为空", name)
		}
		if n := len([]rune(d.Function.Description)); n > 140 {
			t.Errorf("%s: 描述 %d 字，太长（应 ≤140）", name, n)
		}
		params, ok := d.Function.Parameters.(map[string]any)
		if !ok {
			t.Errorf("%s: parameters 不是 object", name)
			continue
		}
		if params["type"] != "object" {
			t.Errorf("%s: parameters.type = %v, want object", name, params["type"])
		}
		if _, ok := params["properties"]; !ok {
			t.Errorf("%s: parameters 缺 properties", name)
		}
	}
}

func TestTool_dailyPassword_closed(t *testing.T) {
	b := newToolTestBridge(t)
	got, err := callTool(t, b, &Event{UserID: 1, SelfID: 2}, "daily_password", nil)
	if err != nil {
		t.Fatalf("关闭数据源不该报错: %v", err)
	}
	if !strings.Contains(got, "关闭") {
		t.Errorf("应提示已关闭，实际 %q", got)
	}
}

func TestTool_market_closed(t *testing.T) {
	b := newToolTestBridge(t)
	// 数据源关闭时返回 error 是**设计**：工具失败要让模型知道，而不是编内容
	for _, kind := range []string{"craft", "material", "ammo", ""} {
		_, err := callTool(t, b, &Event{UserID: 1, SelfID: 2}, "market", map[string]any{"kind": kind})
		if err == nil {
			t.Errorf("kind=%q 数据源关闭应返回错误", kind)
			continue
		}
		if !strings.Contains(err.Error(), "关闭") {
			t.Errorf("kind=%q 错误信息应说明已关闭，实际 %v", kind, err)
		}
	}
}

func TestTool_charts_closed(t *testing.T) {
	b := newToolTestBridge(t)
	// 关闭数据源时返回 error 是设计：宁可报错也不许编数据
	for _, name := range []string{"chart_password", "chart_market", "chart_events", "draw_chart"} {
		_, err := callTool(t, b, &Event{UserID: 1, SelfID: 2}, name, map[string]any{})
		if err == nil {
			t.Errorf("%s 数据源关闭应返回错误（不能编数据）", name)
		}
	}
}

func TestTool_gunsmith(t *testing.T) {
	b := newToolTestBridge(t)
	ev := &Event{UserID: 1, SelfID: 2}

	got, err := callTool(t, b, ev, "gunsmith_code", map[string]any{"weapon": "M700"})
	if err != nil {
		t.Fatalf("空库不该报错: %v", err)
	}
	if !strings.Contains(got, "没有") {
		t.Errorf("空库应提示没有，实际 %q", got)
	}

	card := "keys: M700, M700改枪, M700配装, M700改枪码, M700码\n---\n改枪码：\n\n- 短管红点版：6LKJIG80EU90O684D8QL5\n"
	if err := os.WriteFile(filepath.Join(b.cfg().KBDir, "改枪码-M700.md"), []byte(card), 0o644); err != nil {
		t.Fatal(err)
	}
	resetKBCache()
	got, err = callTool(t, b, ev, "gunsmith_code", map[string]any{"weapon": "M700"})
	if err != nil {
		t.Fatalf("查已存在的枪报错: %v", err)
	}
	if !strings.Contains(got, "6LKJIG80EU90O684D8QL5") {
		t.Errorf("应返回码，实际 %q", got)
	}

	// 列表走的是「汇总卡」（含"目前收录"字样），不是单枪卡——按真实结构造一张
	summary := "keys: 改枪码, 改枪, 配装, 改枪方案\n---\n目前收录的枪型：\n\n- M700：1 套\n"
	if err := os.WriteFile(filepath.Join(b.cfg().KBDir, "改枪码-汇总.md"), []byte(summary), 0o644); err != nil {
		t.Fatal(err)
	}
	resetKBCache()
	got, err = callTool(t, b, ev, "gunsmith_card_list", nil)
	if err != nil {
		t.Fatalf("列表报错: %v", err)
	}
	if !strings.Contains(got, "M700") {
		t.Errorf("列表应含 M700，实际 %q", got)
	}
}

func TestTool_stickerTemplates(t *testing.T) {
	b := newToolTestBridge(t)
	ev := &Event{UserID: 1, SelfID: 2}
	got, err := callTool(t, b, ev, "list_sticker_templates", nil)
	if err != nil {
		t.Fatalf("列模板报错: %v", err)
	}
	for _, want := range []string{"wave", "starry", "scream", "pearl", "angry"} {
		if !strings.Contains(got, want) {
			t.Errorf("模板列表缺 %q:\n%s", want, got)
		}
	}

	got, err = callTool(t, b, ev, "get_sticker_template", map[string]any{"name": "wave"})
	if err != nil {
		t.Fatalf("取规格报错: %v", err)
	}
	if strings.Contains(got, "<svg") {
		t.Error("不该返回 SVG 源码（模型会照抄）")
	}
	if strings.TrimSpace(got) == "" {
		t.Error("规格为空")
	}
}

func TestTool_drawSticker_template(t *testing.T) {
	b := newToolTestBridge(t)
	got, err := callTool(t, b, &Event{UserID: 1, SelfID: 2}, "draw_sticker", map[string]any{"template": "wave"})
	if err != nil {
		t.Fatalf("模板直出报错: %v", err)
	}
	if strings.TrimSpace(got) == "" {
		t.Error("应返回结果说明")
	}
}

func TestTool_sendPet(t *testing.T) {
	b := newToolTestBridge(t)
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}
	for _, state := range []string{"", "angry", "生气", "meme-cry"} {
		got, err := callTool(t, b, ev, "send_pet", map[string]any{"state": state})
		if err != nil {
			t.Errorf("state=%q 报错: %v", state, err)
			continue
		}
		if strings.TrimSpace(got) == "" {
			t.Errorf("state=%q 返回空", state)
		}
	}
	got, err := callTool(t, b, ev, "send_pet", map[string]any{"state": "greet", "deco": "blush,frame", "text": "早"})
	if err != nil {
		t.Fatalf("带装饰报错: %v", err)
	}
	t.Logf("send_pet(deco): %s", got)
}

func TestTool_sendSticker_noDir(t *testing.T) {
	b := newToolTestBridge(t)
	got, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2}, "send_sticker", nil)
	if err != nil {
		t.Fatalf("空表情目录不该报错: %v", err)
	}
	if strings.TrimSpace(got) == "" {
		t.Error("应返回说明")
	}
}

func TestTool_recallAndRemember(t *testing.T) {
	b := newToolTestBridge(t)
	ev := &Event{MessageType: "private", UserID: 1001, SelfID: 2}
	got, err := callTool(t, b, ev, "recall_user", nil)
	if err != nil {
		t.Fatalf("recall 报错: %v", err)
	}
	if strings.TrimSpace(got) == "" {
		t.Error("recall 应返回说明")
	}
	if _, err := callTool(t, b, ev, "remember_note", map[string]any{"note": "喜欢 M700"}); err != nil {
		t.Fatalf("remember 报错: %v", err)
	}
	got, err = callTool(t, b, ev, "recall_user", nil)
	if err != nil {
		t.Fatalf("recall 报错: %v", err)
	}
	if !strings.Contains(got, "M700") {
		t.Errorf("recall 应含刚记的笔记，实际 %q", got)
	}
}

// 「特点：」前缀 → 写进特征标签（而不是普通笔记），并出现在 Describe 里。
func TestTool_rememberTrait(t *testing.T) {
	b := newToolTestBridge(t)
	ev := &Event{MessageType: "private", UserID: 2002, SelfID: 2}
	got, err := callTool(t, b, ev, "remember_note", map[string]any{"note": "特点：爱问配置"})
	if err != nil {
		t.Fatalf("记特点报错: %v", err)
	}
	if !strings.Contains(got, "特点") {
		t.Errorf("应确认记的是特点，实际 %q", got)
	}
	u, ok := b.mem.Lookup(2002)
	if !ok || len(u.Traits) == 0 {
		t.Fatalf("Traits 未写入: %+v", u)
	}
	if u.Traits[0] != "爱问配置" {
		t.Errorf("trait = %q, want 爱问配置", u.Traits[0])
	}
	d := b.mem.Describe(2002)
	if !strings.Contains(d, "特点：") || !strings.Contains(d, "爱问配置") {
		t.Errorf("Describe 应含特点:\n%s", d)
	}
}

// send_voice：命中缓存 → 发 record；未预录 → 明确说"没录"；未配置 → 报错。
func TestTool_sendVoice(t *testing.T) {
	fakeMP3 := []byte("ID3fake-mp3-payload")
	var gotToken string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-TTS-Token")
		switch r.URL.Path {
		case "/tts":
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Text == "跪下。" { // 预录过的
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write(fakeMP3)
				return
			}
			w.WriteHeader(http.StatusAccepted) // 未预录
			_, _ = w.Write([]byte(`{"available":["跪下。","滚。"]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()

	b := newToolTestBridgeWith(t, func(c *Config) {
		c.TTSURL = ts.URL
		c.TTSToken = "tok-123"
	})
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}

	// 命中缓存：应成功，且 token 带上了
	got, err := callTool(t, b, ev, "send_voice", map[string]any{"text": "跪下。"})
	if err != nil {
		t.Fatalf("命中缓存不该报错: %v", err)
	}
	if !strings.Contains(got, "语音") {
		t.Errorf("应确认已发语音，实际 %q", got)
	}
	if gotToken != "tok-123" {
		t.Errorf("鉴权 token 未带上，实际 %q", gotToken)
	}

	// 未预录：应明确说没录，而不是报错
	got, err = callTool(t, b, ev, "send_voice", map[string]any{"text": "这句话没录过"})
	if err != nil {
		t.Fatalf("未预录不该报错: %v", err)
	}
	if !strings.Contains(got, "没预录") {
		t.Errorf("应提示没预录，实际 %q", got)
	}
	// 未命中时应把可用台词回给模型，让它换一句
	if !strings.Contains(got, "跪下") {
		t.Errorf("应列出可用台词，实际 %q", got)
	}

	// 空文本
	got, err = callTool(t, b, ev, "send_voice", map[string]any{"text": "  "})
	if err != nil || got == "" {
		t.Errorf("空文本应给提示: got=%q err=%v", got, err)
	}
}

// 未配置 tts_url 时，工具应报错（而不是静默成功）。
func TestTool_sendVoice_notConfigured(t *testing.T) {
	b := newToolTestBridge(t) // TTSURL 默认空
	_, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2},
		"send_voice", map[string]any{"text": "跪下。"})
	if err == nil {
		t.Fatal("未配置时应报错")
	}
	if !strings.Contains(err.Error(), "未启用") {
		t.Errorf("错误信息应说明未启用，实际 %v", err)
	}
}

// 意图明确（一次性数据工具）拿到结果后，下一轮必须摘掉工具——
// 防止模型反复调同一个工具，白烧轮次和延迟。
func TestToolLoopDefinitiveShortCircuit(t *testing.T) {
	var mu sync.Mutex
	round := 0
	sawToolsOnSecond := true
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Tools []any `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		round++
		cur := round
		hasTools := len(payload.Tools) > 0
		if cur == 2 {
			sawToolsOnSecond = hasTools
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if cur == 1 {
			// 第一轮：调 gunsmith_code（definitive 工具）
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[
				{"id":"c1","type":"function","function":{"name":"gunsmith_code","arguments":"{\"weapon\":\"M700\"}"}}]}}]}`)
			return
		}
		// 第二轮：应已无工具，直接给答案
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"M700 就这一套。"}}]}`)
	}))
	defer gw.Close()

	cfg := Default()
	cfg.GatewayBase = gw.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBDir = t.TempDir()
	cfg.KBEnabled = true
	b := New(cfg)
	ev := &Event{MessageType: "private", UserID: 1001, SelfID: 2}
	ans, err := b.chat("private:1001", ev, "M700 改枪码", "M700 改枪码", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if !strings.Contains(ans, "M700") {
		t.Errorf("应返回答案，得到 %q", ans)
	}
	if sawToolsOnSecond {
		t.Error("第二轮仍带了工具：definitive 工具拿到结果后应摘掉 tools")
	}
	if round != 2 {
		t.Errorf("应恰好两轮，实际 %d", round)
	}
}
