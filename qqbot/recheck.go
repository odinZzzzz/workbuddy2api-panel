package qqbot

import (
	"log"
	"strings"
	"time"
)

// recheck.go —— 发送前二次分析：这条回复现在还合适吗。
//
// 问题：一次带工具的回复要几秒到十几秒。这期间群里可能已经有人抢答、改口、
// 换话题——回复生成时那句话还对，等发送时就已经突兀了。
//
// 做法：发送前问一次模型"现在还合适吗"。**只在生成期间确有新消息时才问**，
// 群里本来就安静的时候零成本。
//
// 数据类回复（含分享码/密码）跳过重判：用户问的是"码是多少"，答案不会因为
// 别人插了两句话就失效，丢掉反而是错的。

var recheckTimeout = 5 * time.Second

// stillFits 判断 answer 在 fresh（生成期间的新消息）之后是否还值得发。
//
// 失败一律按「还合适」处理：宁可多发一句，也别因为一次判定失败把回复吞了。
func (b *Bridge) stillFits(answer string, fresh []string) bool {
	cfg := b.cfg()
	if !cfg.RecheckEnabled || len(fresh) == 0 {
		return true
	}
	// 含分享码/明确数据的回复不重判：这类答案有事实性，不会因为群聊推进而过时。
	if codePattern.MatchString(answer) {
		return true
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return true
	}

	var sb strings.Builder
	sb.WriteString("你正准备在 QQ 群里发这句话：\n「")
	sb.WriteString(truncateRunes(answer, 300))
	sb.WriteString("」\n\n")
	sb.WriteString("但在这句话生成的期间，群里又出现了新消息：\n")
	start := 0
	if len(fresh) > 6 {
		start = len(fresh) - 6
	}
	for _, f := range fresh[start:] {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		sb.WriteString("- ")
		sb.WriteString(truncateRunes(f, 60))
		sb.WriteString("\n")
	}
	sb.WriteString("\n判断：现在这条回复还合适吗？\n")
	sb.WriteString("还合适：没人抢答、没换话题、没人叫停。\n")
	sb.WriteString("不合适：已经有人答了 / 话题跳了 / 气氛变了 / 对方改口了。\n\n")
	sb.WriteString("只回一个字：发 或 不发")

	msg, err := b.doChatTimeout([]chatMsg{{Role: "user", Content: sb.String()}}, nil, recheckTimeout)
	if err != nil {
		log.Printf("[qqbot] recheck 调用失败（按「照发」处理）: %v", err)
		return true
	}
	ans := strings.TrimSpace(msg.Content)
	send := parseRecheckVerdict(ans)
	log.Printf("[qqbot] recheck → %v（期间 %d 条新消息，模型原文 %q）", send, len(fresh), truncateRunes(ans, 20))
	return send
}

// parseRecheckVerdict 解析模型"发/不发"的回答。
//
// 「不发」必须先判——它含「发」字。
// 解析不了按 true（照发）：漏发一句的代价比吞掉回复大。
func parseRecheckVerdict(ans string) bool {
	head := strings.ToLower(truncateRunes(strings.TrimSpace(ans), 10))
	if head == "" {
		return true
	}
	for _, no := range []string{"不发", "别发", "不要", "否", "no", "skip"} {
		if strings.Contains(head, no) {
			return false
		}
	}
	for _, yes := range []string{"发", "可以", "yes", "send"} {
		if strings.Contains(head, yes) {
			return true
		}
	}
	return true
}
