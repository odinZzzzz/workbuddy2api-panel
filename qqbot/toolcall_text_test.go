package qqbot

import (
	"strings"
	"testing"
)

// toolcall_text_test.go —— 模型把工具调用写成正文时的兜底。
//
// 真实事故：deepseek-v4-flash 把调用写成
//   <tool_call>run_shell
//   {"command":"which adb; pm list packages | grep -i douyin"}</tool_call>
// 原来的循环只看 ToolCalls 字段，于是这段 XML 被当正文发到用户私聊里。

// 用户实际发来的那种格式，必须解析成标准调用。
func TestParseTextToolCalls_RealWorld(t *testing.T) {
	raw := "<tool_call>run_shell\n{\"command\":\"which adb; ls /data/app 2>/dev/null | head; pm list packages 2>/dev/null | grep -i douyin\"}</tool_call>"
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 1 {
		t.Fatalf("应解析出 1 个调用，got %d", len(calls))
	}
	if calls[0].Function.Name != "run_shell" {
		t.Errorf("函数名不对: %s", calls[0].Function.Name)
	}
	if !strings.Contains(calls[0].Function.Arguments, "pm list packages") {
		t.Errorf("参数丢了: %s", calls[0].Function.Arguments)
	}
	if strings.Contains(clean, "tool_call") {
		t.Errorf("正文里不该残留标签: %q", clean)
	}
}

// 带代码围栏的变体也要认。
func TestParseTextToolCalls_Fenced(t *testing.T) {
	raw := "```\n<tool_call>web_search\n{\"query\":\"douyin download\"}</tool_call>\n```"
	_, calls := parseTextToolCalls(raw)
	if len(calls) != 1 || calls[0].Function.Name != "web_search" {
		t.Fatalf("围栏形式没解析出来: %+v", calls)
	}
}

// 参数不是合法 JSON 就**不执行**，但仍然要剥掉标签（别发出去）。
func TestParseTextToolCalls_InvalidJSON(t *testing.T) {
	raw := "<tool_call>run_shell\n{command: 没引号}</tool_call>"
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 0 {
		t.Error("坏参数不该产生调用")
	}
	if strings.Contains(clean, "<tool_call>") {
		t.Errorf("标签应被剥掉，got %q", clean)
	}
}

// 正常文本不受影响。
func TestParseTextToolCalls_NormalText(t *testing.T) {
	raw := "今天密码是 1234，别记错。"
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 0 {
		t.Error("普通文本不该产生调用")
	}
	if clean != raw {
		t.Errorf("普通文本不该被改，got %q", clean)
	}
}

// normalize：解析出调用后，正文要清空（不然调用指令又当回复发出去）。
func TestNormalizeTextToolCalls(t *testing.T) {
	msg := chatRespMsg{
		Content: "本王这就去看看\n<tool_call>run_shell\n{\"command\":\"ls\"}</tool_call>",
	}
	got := normalizeTextToolCalls(msg)
	if len(got.ToolCalls) != 1 {
		t.Fatalf("应提升为 ToolCalls，got %d", len(got.ToolCalls))
	}
	if strings.Contains(got.Content, "tool_call") {
		t.Errorf("正文应剥净，got %q", got.Content)
	}
	if !strings.Contains(got.Content, "这就去看看") {
		t.Errorf("正文里的正常话要留着，got %q", got.Content)
	}
}

// 已经有 ToolCalls 时不要乱动。
func TestNormalizeTextToolCalls_AlreadyStandard(t *testing.T) {
	var tc ToolCall
	tc.Function.Name = "run_shell"
	tc.Function.Arguments = `{"command":"ls"}`
	msg := chatRespMsg{Content: "ok", ToolCalls: []ToolCall{tc}}
	got := normalizeTextToolCalls(msg)
	if len(got.ToolCalls) != 1 || got.Content != "ok" {
		t.Errorf("标准格式不该被改: %+v", got)
	}
}

// strip 是发送前的最后一道闸：多段、跨行、带前后文本都要剥干净。
func TestStripTextToolCalls(t *testing.T) {
	cases := map[string]string{
		"<tool_call>run_shell\n{\"command\":\"ls\"}</tool_call>": "",
		"前面的话<tool_call>a\n{}</tool_call>后面的话":                   "前面的话后面的话",
		"```\n<tool_call>b\n{}</tool_call>\n```":                 "",
		"没有标签的普通文本":                                              "没有标签的普通文本",
	}
	for in, want := range cases {
		if got := stripTextToolCalls(in); got != want {
			t.Errorf("strip(%q) = %q, want %q", in, got, want)
		}
	}
}

// 用户实际遇到的第二种形态：DeepSeek 的 DSML 特殊 token。
// 结尾是 </｜｜DSML｜｜ invoke> 而不是 </tool_call>，旧正则完全匹配不到。
func TestParseTextToolCalls_DSML(t *testing.T) {
	raw := "<tool_call>rewrite_self\n{\"content\": \"我是一条活了很久的龙，名字叫烬。\"}</｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>"
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 1 {
		t.Fatalf("DSML 形态应解析出 1 个调用，got %d（clean=%q）", len(calls), clean)
	}
	if calls[0].Function.Name != "rewrite_self" {
		t.Errorf("函数名不对: %s", calls[0].Function.Name)
	}
	if !strings.Contains(calls[0].Function.Arguments, "名字叫烬") {
		t.Errorf("参数丢了: %s", calls[0].Function.Arguments)
	}
	if strings.Contains(clean, "tool_call") || strings.Contains(clean, "DSML") {
		t.Errorf("正文里不该残留标签: %q", clean)
	}
}

// DSML 前后还有正常文字时，文字要留着、标签要没了。
func TestParseTextToolCalls_DSMLWithProse(t *testing.T) {
	raw := "我想想\n<tool_call>run_shell\n{\"command\":\"ls\"}</｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>\n好了"
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 1 {
		t.Fatalf("应解析出 1 个调用，got %d", len(calls))
	}
	if !strings.Contains(clean, "我想想") || !strings.Contains(clean, "好了") {
		t.Errorf("前后正文应保留，got %q", clean)
	}
	if strings.Contains(clean, "DSML") || strings.Contains(clean, "<") {
		t.Errorf("标签应剥净，got %q", clean)
	}
}

// strip 对 DSML 也要生效（这是发出去的最后一道闸）。
func TestStripTextToolCalls_DSML(t *testing.T) {
	raw := "<tool_call>rewrite_self\n{\"content\":\"x\"}</｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>"
	if got := stripTextToolCalls(raw); got != "" {
		t.Errorf("DSML 块应被剥空，got %q", got)
	}
}

// 嵌套对象 + 字符串里的花括号，括号匹配不能数错。
func TestExtractJSONObjectNested(t *testing.T) {
	s := `{"a":{"b":"}}"}, "c":1} tail`
	obj, n := extractJSONObject(s)
	if obj != `{"a":{"b":"}}"}, "c":1}` {
		t.Errorf("嵌套解析错了: %q", obj)
	}
	if n <= 0 || n > len(s) {
		t.Errorf("消耗字节数不对: %d", n)
	}
}

// ── 2026-11-15 自省空转事故回归 ────────────────────────────────────────────
// 网关把工具调用以 DeepSeek 原生 DSML 塞进 content（没有 <tool_call>）：
// 旧版 parse 认不出 → exploreLoop 一轮 break → 日志「完成（5s）」其实是空转，
// strip 又剥不掉带属性的开标签，loop.go 的空转补偿 (<8 字) 永远不触发。
// 下面三份是 agenda-trace.jsonl 里 11:45 / 12:45 / 18:45 的真实形态。

const dsmlReal1 = `<｜｜DSML｜｜ calls>
<｜｜DSML｜｜ invoke name="gunsmith_card_get">
<｜｜DSML｜｜ parameter name="gun" string="true">AK47

<｜｜DSML｜｜ invoke name="run_shell">
<｜｜DSML｜｜ parameter name="command" string="true">which adb uiautomator screencap dumpsys getevent 2>/dev/null; echo ---; ls /root/explore | head -50</｜｜DSML｜｜ parameter>
</｜｜DSML｜｜ invoke>
</｜｜DSML｜｜ calls>`

const dsmlReal2 = `<｜｜DSML｜｜ calls>
<｜｜DSML｜｜ invoke name="run_shell">
<｜｜DSML｜｜ parameter name="command" string="true">cd /root/explore && pwd && uname -a && ls && which screencap input uiautomator am monkey 2>/dev/null; echo "---"; id

</｜｜DSML｜｜ calls>`

const dsmlReal3 = `<｜｜DSML｜｜ calls>
<｜｜DSML｜｜ invoke name="run_shell">
<｜｜DSML｜｜ parameter name="command" string="true">cd /root/explore 2>/dev/null || mkdir -p /root/explore && cd /root/explore; echo "--- OS ---"; uname -a; cat /etc/os-release 2>/dev/null | head -3; echo "--- TOOLS ---"; for c in python3 pip3 curl wget; do which $c; done

</｜｜DSML｜｜ calls>`

func TestParseTextToolCalls_NativeDSML(t *testing.T) {
	for idx, raw := range []string{dsmlReal1, dsmlReal2, dsmlReal3} {
		clean, calls := parseTextToolCalls(raw)
		if len(calls) == 0 {
			t.Errorf("样本%d：原生 DSML 必须解析出调用，got 0（clean=%q）", idx+1, clean)
			continue
		}
		if clean != "" {
			t.Errorf("样本%d：正文里不该残留命令/标签，got %q", idx+1, clean)
		}
		for _, c := range calls {
			if c.Function.Name == "" || c.ID == "" || c.Type != "function" {
				t.Errorf("样本%d：调用字段不完整: %+v", idx+1, c)
			}
			if !strings.Contains(c.Function.Arguments, "command") && !strings.Contains(c.Function.Arguments, "gun") {
				t.Errorf("样本%d：参数丢了: %s", idx+1, c.Function.Arguments)
			}
		}
	}
}

func TestParseTextToolCalls_NativeDSML_MultiInvoke(t *testing.T) {
	clean, calls := parseTextToolCalls(dsmlReal1)
	if len(calls) != 2 {
		t.Fatalf("11:45 真实样本有两个 invoke，应解析出 2 个，got %d（clean=%q）", len(calls), clean)
	}
	if calls[0].Function.Name != "gunsmith_card_get" || !strings.Contains(calls[0].Function.Arguments, "AK47") {
		t.Errorf("第一个调用应是 gunsmith_card_get(AK47): %+v", calls[0])
	}
	if calls[1].Function.Name != "run_shell" || !strings.Contains(calls[1].Function.Arguments, "which adb") {
		t.Errorf("第二个调用应是 run_shell(which adb...): %+v", calls[1])
	}
}

func TestNormalizeTextToolCalls_NativeDSML(t *testing.T) {
	got := normalizeTextToolCalls(chatRespMsg{Content: dsmlReal3})
	if len(got.ToolCalls) != 1 {
		t.Fatalf("应提升为 ToolCalls，got %d", len(got.ToolCalls))
	}
	if got.Content != "" {
		t.Errorf("正文应剥净（否则空转补偿失效），got %q", got.Content)
	}
	// 命令体必须完整：别被 parameter 关标签或下一段标签截成半截。
	args := got.ToolCalls[0].Function.Arguments
	for _, frag := range []string{"mkdir -p /root/explore", "cat /etc/os-release", "for c in python3 pip3 curl wget"} {
		if !strings.Contains(args, frag) {
			t.Errorf("命令片段丢了 %q: %s", frag, args)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(args), `"}`) {
		t.Errorf("参数不是完整 JSON: %s", args)
	}
}

func TestStripTextToolCalls_NativeDSML(t *testing.T) {
	for idx, raw := range []string{dsmlReal1, dsmlReal2, dsmlReal3} {
		if got := stripTextToolCalls(raw); got != "" {
			t.Errorf("样本%d：strip 后必须为空，got %q", idx+1, got)
		}
	}
	// 单独带属性的开/关标签，每个都得能剥（旧正则只认不带属性的关标签）
	tags := []string{
		`<｜｜DSML｜｜ calls>`, `</｜｜DSML｜｜ calls>`,
		`<｜｜DSML｜｜ invoke name="run_shell">`, `</｜｜DSML｜｜ invoke>`,
		`<｜｜DSML｜｜ parameter name="command" string="true">`, `</｜｜DSML｜｜ parameter>`,
	}
	for _, tag := range tags {
		if got := stripTextToolCalls(tag); got != "" {
			t.Errorf("标签没剥净: %q -> %q", tag, got)
		}
	}
}

// 坏参数不许变成调用，但标签照样剥净（不能把半截命令发给用户）。
func TestParseTextToolCalls_NativeDSML_InvalidParam(t *testing.T) {
	raw := `<｜｜DSML｜｜ calls><｜｜DSML｜｜ invoke name="run_shell">` +
		`<｜｜DSML｜｜ parameter name="command" string="true">ls -la` +
		`</｜｜DSML｜｜ parameter></｜｜DSML｜｜ invoke></｜｜DSML｜｜ calls>`
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 1 {
		t.Fatalf("string 参数是任意文本，应照常成一个调用，got %d", len(calls))
	}
	if clean != "" {
		t.Errorf("残留: %q", clean)
	}
}

// 普通文本里含 "DSML" 字样不该被误解析。
func TestParseTextToolCalls_DSMLProseUnchanged(t *testing.T) {
	raw := "我在文档里写了 DSML 这个缩写，还有 invoke 和 parameter 两个词。"
	clean, calls := parseTextToolCalls(raw)
	if len(calls) != 0 || clean != raw {
		t.Errorf("普通散文不该被改: calls=%d clean=%q", len(calls), clean)
	}
}
