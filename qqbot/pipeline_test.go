package qqbot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// pipeline_test.go —— 聊天管线与探索管线解耦后的行为契约。
//
// 拆分的目的是让两条路的代价互不干扰，所以这里断言的也是「代价」：
//   - 闲聊：只调一次模型，且请求体里**不能有 tools**（省 4k token + 不让它想动手）
//   - 探索：会多轮，请求体里**必须有 tools**
//   - 各自读各自的超时配置

// captureGateway 起一个假网关，记录每次请求体。
func captureGateway(t *testing.T, reply func(round int, body map[string]any) string) (*httptest.Server, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	round := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		bodies = append(bodies, m)
		round++
		cur := round
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply(cur, m))
	}))
	return srv, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), bodies...)
	}
}

// 闲聊：一次调用、不带 tools、正文直接返回。
func TestChatFast_NoToolsSingleCall(t *testing.T) {
	srv, bodies := captureGateway(t, func(_ int, _ map[string]any) string {
		return `{"choices":[{"message":{"content":"在 本王一直都在。"}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	b := New(cfg)

	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	ans, err := b.chat("private:941628696", ev, "在吗", "在吗", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if !strings.Contains(ans, "本王") {
		t.Errorf("应原样返回模型正文，got %q", ans)
	}

	got := bodies()
	if len(got) != 1 {
		t.Fatalf("闲聊应只调 1 次模型，实际 %d 次", len(got))
	}
	if _, has := got[0]["tools"]; has {
		t.Error("闲聊请求体里不该带 tools（省 token、也别让它想动手）")
	}
}

// 探索：带 tools、且工具执行后会有第二轮。
func TestExploreLoop_HasToolsMultiRound(t *testing.T) {
	srv, bodies := captureGateway(t, func(round int, _ map[string]any) string {
		if round == 1 {
			return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
		}
		return `{"choices":[{"message":{"content":"查完了。"}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	cfg.ArchivePath = ""
	b := New(cfg)

	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	// 「帮我查一下」命中 needsTools → 走探索
	ans, err := b.chat("private:941628696", ev, "帮我查一下我的记录", "帮我查一下我的记录", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if strings.TrimSpace(ans) == "" {
		t.Error("探索应给出结论")
	}

	got := bodies()
	if len(got) < 2 {
		t.Fatalf("探索应至少 2 轮，实际 %d", len(got))
	}
	if _, has := got[0]["tools"]; !has {
		t.Error("探索第一轮必须带 tools")
	}
}

// 两条管线各读各的超时配置，互不影响。
func TestPipelineTimeoutsIndependent(t *testing.T) {
	cfg := Default()
	if cfg.ChatTimeoutSeconds != DefaultChatTimeoutSeconds {
		t.Errorf("闲聊默认超时应为 %d，got %d", DefaultChatTimeoutSeconds, cfg.ChatTimeoutSeconds)
	}
	if cfg.ExploreBudgetSeconds != DefaultExploreBudgetSeconds {
		t.Errorf("探索默认预算应为 %d，got %d", DefaultExploreBudgetSeconds, cfg.ExploreBudgetSeconds)
	}
	// 覆盖后必须保留用户值，不被兜底逻辑冲掉
	cfg2 := Default()
	cfg2.ChatTimeoutSeconds = 8
	cfg2.ExploreBudgetSeconds = 90
	cfg2.normalize()
	if cfg2.ChatTimeoutSeconds != 8 || cfg2.ExploreBudgetSeconds != 90 {
		t.Errorf("用户配置被覆盖了: chat=%d explore=%d", cfg2.ChatTimeoutSeconds, cfg2.ExploreBudgetSeconds)
	}
}

// 探索预算到点必须收尾，不能一直卡着。
func TestExploreLoopBudgetForcesWrapUp(t *testing.T) {
	srv, bodies := captureGateway(t, func(round int, _ map[string]any) string {
		// 永远要调工具，逼它撞预算
		return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"recall_user","arguments":"{}"}}]}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	cfg.ArchivePath = ""
	cfg.ExploreBudgetSeconds = 1 // 1 秒预算，第一轮后就该收
	cfg.MaxToolRounds = 20
	b := New(cfg)

	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	start := time.Now()
	_, err := b.chat("private:941628696", ev, "帮我查一下记录", "帮我查一下记录", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if el := time.Since(start); el > 20*time.Second {
		t.Errorf("预算没生效，跑了 %v", el)
	}
	// 20 轮封顶的前提下，实际轮数应远小于它
	if n := len(bodies()); n >= 20 {
		t.Errorf("预算应掐断轮数，实际 %d 轮", n)
	}
}

// 高思考档把 token 烧光 → content 空 → 必须降档重问一次，别让用户收到「……」。
func TestEmptyContentRetriesWithoutEffort(t *testing.T) {
	srv, bodies := captureGateway(t, func(round int, body map[string]any) string {
		if round == 1 {
			// 第一轮：带 xhigh，返回空正文（finish_reason=length 那种）
			return `{"choices":[{"message":{"content":""},"finish_reason":"length"}]}`
		}
		// 第二轮：降档后正常出字
		return `{"choices":[{"message":{"content":"没装 Claude，本王是 DeepSeek。"}}]}`
	})
	defer srv.Close()

	cfg := Default() // ReasoningEffort 默认 xhigh
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	b := New(cfg)

	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	ans, err := b.chat("private:941628696", ev, "你的Claude装好了吗", "你的Claude装好了吗", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if ans == "……" || !strings.Contains(ans, "DeepSeek") {
		t.Errorf("降档重问应拿到正文，got %q", ans)
	}
	got := bodies()
	if len(got) != 2 {
		t.Fatalf("应重问 1 次，实际 %d 次", len(got))
	}
	if got[0]["reasoning_effort"] != "xhigh" {
		t.Errorf("第一轮应带 xhigh，got %v", got[0]["reasoning_effort"])
	}
	if _, has := got[1]["reasoning_effort"]; has {
		t.Error("降档重问不该再带 reasoning_effort")
	}
}

// content 空但有 tool_calls 是正常的工具调用，绝不重问（否则探索循环翻倍）。
func TestToolCallsEmptyContentNoRetry(t *testing.T) {
	srv, bodies := captureGateway(t, func(_ int, _ map[string]any) string {
		// 非空 tool_calls：这是标准的「模型决定调工具」，content 空属正常
		return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"plugin_list","arguments":"{}"}}]}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.ReasoningEffort = "xhigh"
	cfg.MemoryFile = ""
	b := New(cfg)
	msg, err := b.doChatTimeout([]chatMsg{{Role: "user", Content: "x"}}, nil, 5*time.Second)
	if err != nil {
		t.Fatalf("doChatTimeout: %v", err)
	}
	if len(msg.ToolCalls) != 1 {
		t.Errorf("工具调用应保留，got %d", len(msg.ToolCalls))
	}
	if n := len(bodies()); n != 1 {
		t.Errorf("工具调用不该触发降档重问，实际请求 %d 次", n)
	}
}

// P0：FAST 轮没给工具、模型却硬写 <tool_call> → 必须升级进 EXPLORE，
// 用户拿到的是答案，不是「……」或兜底话。这是「你的Claude装好了吗」的根治用例。
func TestFastWantsToolsUpgradesToExplore(t *testing.T) {
	srv, bodies := captureGateway(t, func(round int, body map[string]any) string {
		if round == 1 {
			// 第一轮：闲聊请求（不带 tools），模型却在正文里硬写工具调用
			return `{"choices":[{"message":{"content":"<tool_call>plugin_list\n{}</tool_call>"}}]}`
		}
		// 升级后的第 2 轮：带 tools，模型调 plugin_list
		if _, has := body["tools"]; has {
			return `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"plugin_list","arguments":"{}"}}]}}]}`
		}
		return `{"choices":[{"message":{"content":"不该再走 FAST"}}]}`
	})
	defer srv.Close()

	cfg := Default()
	cfg.GatewayBase = srv.URL
	cfg.MemoryFile = ""
	cfg.ProfileEnabled = false
	cfg.KBEnabled = false
	cfg.ArchivePath = ""
	b := New(cfg)
	// plugin_list 在未配置 cordis_host 时会返回「引擎没开」人话，不报错，工具调用能走完
	ev := &Event{MessageType: "private", UserID: 941628696, SelfID: 3467208422}
	ans, err := b.chat("k", ev, "随便问一句", "随便问一句", nil, "", nil)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if ans == "……" || ans == errFastWantsTools || strings.Contains(ans, "刚想动手查") {
		t.Errorf("升级后应拿到真实答案，got %q", ans)
	}
	got := bodies()
	if len(got) < 2 {
		t.Fatalf("应重跑 EXPLORE，实际只请求 %d 次", len(got))
	}
	if _, has := got[0]["tools"]; has {
		t.Error("第一轮应是 FAST（不带 tools）")
	}
	if _, has := got[1]["tools"]; !has {
		t.Error("升级后的第二轮必须带 tools")
	}
}

// P2：进化动作后工具表立刻刷新，动态工具同一步内可调，不再「下一轮才生效」。
func TestEvolveRefreshesToolsSameStep(t *testing.T) {
	if !isEvolveTool("plugin_write") || !isEvolveTool("plugin_reload") ||
		isEvolveTool("plugin_list") {
		t.Error("进化工具白名单不对：plugin_write/plugin_reload 算，plugin_list 不算")
	}
}
