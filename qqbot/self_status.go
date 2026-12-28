package qqbot

import "strings"

func selfStatusReply(text string) (string, bool) {
	t := strings.ToLower(text)
	asksClaude := strings.Contains(t, "claude")
	asksInstall := strings.Contains(t, "装好") || strings.Contains(t, "装了") ||
		strings.Contains(t, "装") || strings.Contains(t, "安装") ||
		strings.Contains(t, "cli") || strings.Contains(t, "好了吗") || strings.Contains(t, "好了没")
	if asksClaude && asksInstall {
		return "没装 Claude。本王写插件、改自己全走 DeepSeek（deepseek_code），不靠外部 CLI。", true
	}
	return "", false
}
