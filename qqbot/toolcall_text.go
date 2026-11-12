package qqbot

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// toolcall_text.go —— 兜住「模型把工具调用写成正文」这种退化。
//
// 实测（deepseek-v4-flash，小米11 端的 qqbot）：模型偶尔不走 OpenAI 的
// tool_calls 字段，而是把调用写成 XML 塞进 content：
//
//	<tool_call>run_shell
//	{"command":"which adb; pm list packages | grep -i douyin"}</tool_call>
//
// 原来的循环只看 len(msg.ToolCalls)，于是这段 XML 被当成"回复正文"
// 直接发到用户私聊里——用户看到的就是代码块，功能也没执行。
//
// 两道防线：
//  1. normalizeTextToolCalls：解析出来真执行（用户本来就想让它做事）
//  2. stripTextToolCalls：无论在哪条路径，发出去之前一定剥干净

// reTextToolCall 匹配 <tool_call>名字\nJSON参数</tool_call>。
// 名字放宽到点号（有些模型写 mcp.xxx），参数用非贪婪吃到结束标签。
var reTextToolCall = regexp.MustCompile(`(?s)<tool_call>\s*([A-Za-z_][\w.\-]*)\s*\n?(.*?)</tool_call>`)

// 有些模型还会用 ```tool_call 围栏或裸的 invoke 标签，一并收了。
var reCodeFenceToolCall = regexp.MustCompile("(?s)```(?:tool_call|json)?\\s*<tool_call>\\s*([A-Za-z_][\\w.\\-]*)\\s*\\n?(.*?)</tool_call>\\s*```")
var reAnyToolCallTag = regexp.MustCompile(`(?s)<tool_call>.*?</tool_call>`)

// parseTextToolCalls 从 content 里抽出工具调用，返回（剩余正文, 调用列表）。
//
// 参数必须是合法 JSON 才认——模型有时会写半截或带注释，
// 那种宁可不执行（留给 strip 剥掉），也不要拿坏参数去调工具。
func parseTextToolCalls(content string) (string, []ToolCall) {
	if !strings.Contains(content, "<tool_call>") {
		return content, nil
	}
	var calls []ToolCall
	for i, m := range reTextToolCall.FindAllStringSubmatch(content, -1) {
		name := strings.TrimSpace(m[1])
		args := strings.TrimSpace(m[2])
		// 去掉可能的代码围栏残留
		args = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(args, "```json"), "```"))
		args = strings.TrimSpace(strings.Trim(args, "`"))
		if name == "" || args == "" || !json.Valid([]byte(args)) {
			continue
		}
		var tc ToolCall
		tc.ID = fmt.Sprintf("txt-%d", i+1)
		tc.Type = "function"
		tc.Function.Name = name
		tc.Function.Arguments = args
		calls = append(calls, tc)
	}
	clean := reAnyToolCallTag.ReplaceAllString(content, "")
	return strings.TrimSpace(clean), calls
}

// normalizeTextToolCalls 把 content 里的 XML 调用提升成标准 ToolCalls。
// 解析出东西时同时清空正文（避免调用指令又当回复发出去）。
func normalizeTextToolCalls(msg chatRespMsg) chatRespMsg {
	if len(msg.ToolCalls) > 0 {
		return msg
	}
	clean, calls := parseTextToolCalls(msg.Content)
	if len(calls) == 0 {
		return msg
	}
	msg.ToolCalls = calls
	msg.Content = clean
	return msg
}

// stripTextToolCalls 发出去之前的最后一道闸：任何残留的 <tool_call> 块都剥掉。
// 只剥标签块，不碰正常文本。
func stripTextToolCalls(s string) string {
	if !strings.Contains(s, "<tool_call>") {
		return s
	}
	s = reCodeFenceToolCall.ReplaceAllString(s, "")
	s = reAnyToolCallTag.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}
