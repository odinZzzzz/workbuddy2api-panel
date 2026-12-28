package qqbot

import (
	"strings"
	"unicode"
)

// normalizeEcho 去掉空白与标点，只留字面内容，用于判断"是不是把对方原话回敬了一遍"。
func normalizeEcho(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// isEchoOfUser 判断回复是否等于用户这条原话（复读）。
//
// 实测退化案例：用户把兜底句原样贴回来，bot 又把同一句发一遍——看着像坏掉了。
// 只在"完全一致且够长"时判定，避免把"用户让我复述 在线"这类正常应答误杀。
func isEchoOfUser(answer, userText string) bool {
	a, u := normalizeEcho(answer), normalizeEcho(userText)
	// 门槛 5 字：短句（在线/好/嗯）重复属于正常对话，长句原样回敬才是故障。
	if len([]rune(a)) < 5 {
		return false
	}
	return a == u
}
