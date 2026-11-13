package qqbot

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// toolcall_text.go —— 兜住「模型把工具调用写成正文」这种退化。
//
// 实测两种形态都会出现：
//
//	① 纯 XML
//	<tool_call>run_shell
//	{"command":"which adb"}</tool_call>
//
//	② DeepSeek 的 DSML 特殊 token（更常见，更坑）
//	<tool_call>rewrite_self
//	{"content":"..."}</｜｜DSML｜｜ parameter>
//	</｜｜DSML｜｜ invoke>
//
// 旧实现用 `<tool_call>.*?</tool_call>` 匹配，遇到 ② 直接漏——因为结尾根本不是
// `</tool_call>`，于是整段被当正文发到用户私聊里。
//
// 现在改成**括号匹配**提取 JSON：不依赖任何结束标签，只要 JSON 完整就能拿出来，
// 然后从正文里整段删掉（连同后面残留的 DSML 标签一起吞）。
//
// 两道防线：
//  1. normalizeTextToolCalls：解析出来真执行（用户本来就想让它做事）
//  2. stripTextToolCalls：发出去之前一定剥干净（send() 里统一调用）

const toolCallOpen = "<tool_call>"

// reResidualTag 独立出现的残留标签（不在 tool_call 块内的）。
// 覆盖 DSML 的 invoke/parameter 和各种收尾写法。
var reResidualTag = regexp.MustCompile(`(?s)</?[｜|]{0,2}DSML[｜|]{0,2}\s*(?:invoke|parameter|tool_call)?\s*>`)

// reEmptyFence 剥掉内容后只剩一对三反引号的围栏。
// 模型常写成 ```\n<tool_call>...</tool_call>\n```，块剥完就剩空围栏，发出去很难看。
var reEmptyFence = regexp.MustCompile("(?s)```[a-zA-Z0-9_]*\\s*```")

// isToolNameChar 工具名允许的字符（含点号，有些模型写 mcp.xxx）。
func isToolNameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.'
}

// extractJSONObject 从 s 开头找第一个 '{'，按括号深度取出完整的 JSON 对象。
//
// 为什么不用正则：JSON 里可能有嵌套对象、字符串里的花括号、转义引号，
// 正则数不清。手写扫描一次到底，返回（对象文本, 消耗的字节数）。
func extractJSONObject(s string) (string, int) {
	start := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			start = i
			break
		}
		// 遇到明显不是参数的东西就停（比如下一个标签）
		if s[i] == '<' {
			return "", 0
		}
	}
	if start < 0 {
		return "", 0
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1], i + 1
			}
		}
	}
	return "", 0
}

// skipToolCallTail 吞掉参数后面残留的收尾标签。
//
// 覆盖：</tool_call>、</｜｜DSML｜｜ invoke>、</｜｜DSML｜｜ parameter>、
// 以及只有 `｜｜DSML｜｜ parameter>` 没有开头的写法。
func skipToolCallTail(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	for {
		// 以 < 或 ｜（全角竖线，UTF-8 三字节）开头才可能是标签。
		// 注意不能用 s[0] != '｜' —— '｜' 是 rune，赋给 byte 会溢出。
		if s == "" || (!strings.HasPrefix(s, "<") &&
			!strings.HasPrefix(s, "｜") && !strings.HasPrefix(s, "|")) {
			return s
		}
		end := -1
		if i := strings.IndexByte(s, '>'); i >= 0 {
			end = i + 1
		}
		if end < 0 {
			return s
		}
		// 只有确实是标签形态才吞，否则别误吃正文里的 < 或 ｜
		seg := s[:end]
		if !strings.Contains(seg, "tool_call") && !strings.Contains(seg, "DSML") &&
			!strings.Contains(seg, "invoke") && !strings.Contains(seg, "parameter") {
			return s
		}
		s = strings.TrimLeft(s[end:], " \t\r\n")
	}
}

// parseTextToolCalls 从 content 里抽出工具调用，返回（剩余正文, 调用列表）。
//
// 参数必须是合法 JSON 才认——坏参数宁可不执行（留给 strip 剥掉），
// 也不要拿坏参数去调工具。
func parseTextToolCalls(content string) (string, []ToolCall) {
	if !strings.Contains(content, toolCallOpen) {
		// 没有 <tool_call> 但可能有裸的 DSML 残留，也要清掉
		out := reResidualTag.ReplaceAllString(content, "")
		out = reEmptyFence.ReplaceAllString(out, "")
		return strings.TrimSpace(out), nil
	}

	var calls []ToolCall
	var clean strings.Builder
	rest := content

	for {
		idx := strings.Index(rest, toolCallOpen)
		if idx < 0 {
			clean.WriteString(rest)
			break
		}
		clean.WriteString(rest[:idx]) // 标签之前的正文保留

		after := rest[idx+len(toolCallOpen):]
		after = strings.TrimLeft(after, " \t\r\n")

		// 函数名
		nameEnd := 0
		for nameEnd < len(after) && isToolNameChar(after[nameEnd]) {
			nameEnd++
		}
		name := after[:nameEnd]
		after = strings.TrimLeft(after[nameEnd:], " \t\r\n")

		// 参数：括号匹配
		args, consumed := extractJSONObject(after)

		if name != "" && args != "" && json.Valid([]byte(args)) {
			var tc ToolCall
			tc.ID = fmt.Sprintf("txt-%d", len(calls)+1)
			tc.Type = "function"
			tc.Function.Name = name
			tc.Function.Arguments = args
			calls = append(calls, tc)
		}

		if consumed <= 0 {
			// 没找到 JSON，别死循环：跳到下一个标签之后
			if next := strings.Index(after, toolCallOpen); next >= 0 {
				rest = after[next:]
				continue
			}
			rest = ""
			break
		}
		rest = skipToolCallTail(after[consumed:])
	}

	out := clean.String()
	out = reResidualTag.ReplaceAllString(out, "")
	out = reEmptyFence.ReplaceAllString(out, "")
	return strings.TrimSpace(out), calls
}

// normalizeTextToolCalls 把 content 里的工具调用提升成标准 ToolCalls。
func normalizeTextToolCalls(msg chatRespMsg) chatRespMsg {
	if len(msg.ToolCalls) > 0 {
		return msg
	}
	clean, calls := parseTextToolCalls(msg.Content)
	if len(calls) == 0 {
		// 没解析出调用，但可能剥掉了残留标签——正文要跟着更新
		msg.Content = clean
		return msg
	}
	msg.ToolCalls = calls
	msg.Content = clean
	return msg
}

// stripTextToolCalls 发出去之前的最后一道闸。
func stripTextToolCalls(s string) string {
	if !strings.Contains(s, toolCallOpen) && !strings.Contains(s, "DSML") {
		return s
	}
	clean, _ := parseTextToolCalls(s)
	return clean
}
