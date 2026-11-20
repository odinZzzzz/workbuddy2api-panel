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

// reResidualTag 任意 DSML 标签（开/关、带任意属性、全角或半角竖线）。
//
// 旧版只认「不带属性的关标签」，线上自省轮实际输出的是
//   <｜｜DSML｜｜ calls> / <｜｜DSML｜｜ invoke name="run_shell"> /
//   <｜｜DSML｜｜ parameter name="command" string="true">
// 这些带属性的开标签一个都剥不掉，残渣留在 answer 里被当成「完成」，
// 空转补偿的 <8 字判定也永远不触发（2026-11-15 实测 171 字符残留）。
var reResidualTag = regexp.MustCompile(`(?i)</?[｜|]{0,2}\s*DSML\s*[｜|]{0,2}[^>]*>`)

var (
	reDSMLInvoke    = regexp.MustCompile(`(?i)invoke\b`)
	reDSMLParameter = regexp.MustCompile(`(?i)parameter\b`)
	reDSMLCalls     = regexp.MustCompile(`(?i)calls\b`)
	reDSMLName      = regexp.MustCompile(`(?i)\bname\s*=\s*"([^"]+)"`)
	reDSMLString    = regexp.MustCompile(`(?i)\bstring\s*=\s*"true"`)
)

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
		// 网关偶尔直接吐 DeepSeek 原生 DSML（没有 <tool_call> 包裹）。
		// 这种形态参数在标签后面、不是 JSON，必须走专用解析，否则整段被当正文。
		if reResidualTag.MatchString(content) && reDSMLInvoke.MatchString(content) {
			return parseDSMLToolCalls(content)
		}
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

// parseDSMLToolCalls 解析 DeepSeek 原生 DSML 工具调用。
//
// 线上真实形态（2026-11-15 18:45 自省轮）：
//
//	<｜｜DSML｜｜ calls>
//	<｜｜DSML｜｜ invoke name="run_shell">
//	<｜｜DSML｜｜ parameter name="command" string="true">cd /root/explore; uname -a</｜｜DSML｜｜ parameter>
//	</｜｜DSML｜｜ invoke>
//	</｜｜DSML｜｜ calls>
//
// 与 <tool_call> 形态的区别：参数不是 JSON 对象，而是「标签文本 + 标签体」的键值；
// string="true" 表示值是字符串，其余按 JSON 字面量解析。参数不合法时不产生调用
// （只把标签剥净），绝不把半截命令拿去执行。
func parseDSMLToolCalls(content string) (string, []ToolCall) {
	tags := reResidualTag.FindAllStringIndex(content, -1)
	type pending struct {
		name string
		args map[string]any
	}
	var calls []ToolCall
	var cur *pending
	var clean strings.Builder
	last := 0

	flush := func() {
		if cur == nil {
			return
		}
		raw, err := json.Marshal(cur.args)
		if err == nil && cur.name != "" {
			var tc ToolCall
			tc.ID = fmt.Sprintf("dsml-%d", len(calls)+1)
			tc.Type = "function"
			tc.Function.Name = cur.name
			tc.Function.Arguments = string(raw)
			calls = append(calls, tc)
		}
		cur = nil
	}

	for i := 0; i < len(tags); i++ {
		start, end := tags[i][0], tags[i][1]
		clean.WriteString(content[last:start])
		last = end
		tag := content[start:end]
		closing := strings.HasPrefix(strings.TrimSpace(tag), "</")

		switch {
		case reDSMLParameter.MatchString(tag):
			if closing {
				break // 关标签：值已在下面被跳过
			}
			stop := len(content)
			if i+1 < len(tags) && tags[i+1][0] > end {
				stop = tags[i+1][0]
			}
			value := content[end:stop]
			last = stop // 参数值属于调用体，不进正文
			if cur == nil {
				break
			}
			m := reDSMLName.FindStringSubmatch(tag)
			if len(m) < 2 || m[1] == "" {
				break
			}
			if cur.args == nil {
				cur.args = map[string]any{}
			}
			if reDSMLString.MatchString(tag) {
				cur.args[m[1]] = value
			} else {
				var v any
				if json.Unmarshal([]byte(strings.TrimSpace(value)), &v) == nil {
					cur.args[m[1]] = v
				} else {
					cur.args[m[1]] = strings.TrimSpace(value)
				}
			}
		case reDSMLInvoke.MatchString(tag):
			if closing {
				flush()
			} else {
				flush() // 上一个没关的 invoke 也先落地，绝不丢调用
				name := ""
				if m := reDSMLName.FindStringSubmatch(tag); len(m) > 1 {
					name = m[1]
				}
				cur = &pending{name: name, args: map[string]any{}}
			}
		case reDSMLCalls.MatchString(tag) && closing:
			flush()
		}
	}
	flush()
	clean.WriteString(content[last:])

	out := reResidualTag.ReplaceAllString(clean.String(), "")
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
