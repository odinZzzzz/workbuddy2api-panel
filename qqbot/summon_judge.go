package qqbot

import (
	"log"
	"strings"
)

// summon_judge.go —— 唤醒词的语义裁决。
//
// 为什么需要：gate 的纯规则（词表 + 句式）判不准语气。
//   - 「小八嘎呢」是在叫它
//   - 「小八嘎挺能装」是在说它
//   - 「小八嘎」单独一条，可能是招呼，也可能只是复读
// 这几种词表给不出答案，交给模型走一轮判断，比硬编码启发式准得多。
//
// 成本控制：只有规则判不了（summonUnsure）才调用。明确召唤（在吗/出来/帮/查）、
// 明确提及（小八嘎的视频）、感叹词（我去）都由规则定论，不会走这里。

// summonJudge 返回 true 表示「这条消息是在叫 bot」。
//
// 失败一律按 false（不是）处理：宁可漏一次激活，也别在别人聊别的事时插嘴。
func (b *Bridge) summonJudge(recent []string, text string) bool {
	cfg := b.cfg()
	if !cfg.SummonJudgeEnabled {
		return false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	alias := strings.Join(cfg.ActivationKeywords, "、")
	if strings.TrimSpace(alias) == "" {
		alias = "小八嘎"
	}

	var sb strings.Builder
	sb.WriteString("你在判断一条群聊消息是不是在跟机器人说话。机器人叫「")
	sb.WriteString(alias)
	sb.WriteString("」，自称本王。\n\n")
	// 房间最近消息：判断"这句话是接谁的话"必须看前文。
	if len(recent) > 1 {
		sb.WriteString("最近群聊（旧→新）：\n")
		start := 0
		if len(recent) > 10 {
			start = len(recent) - 10
		}
		for _, r := range recent[start:] {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			sb.WriteString("- ")
			sb.WriteString(truncateRunes(r, 60))
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("当前消息：")
	sb.WriteString(truncateRunes(text, 200))
	sb.WriteString("\n\n")
	sb.WriteString("判断规则：\n")
	sb.WriteString("- 在叫它、问它、让它做事 → 是\n")
	sb.WriteString("- 在聊关于它的事、提到它但不是说给它听 → 否\n")
	sb.WriteString("- 纯感叹、跟它无关、闲聊别的话题 → 否\n\n")
	sb.WriteString("只回一个字：是 或 否")

	msg, err := b.doChat([]chatMsg{{Role: "user", Content: sb.String()}}, nil)
	if err != nil {
		log.Printf("[qqbot] summon judge 调用失败（按「否」处理）: %v", err)
		return false
	}
	ans := strings.TrimSpace(msg.Content)
	verdict := parseSummonVerdict(ans)
	log.Printf("[qqbot] summon judge → %v (模型原文 %q)", verdict, truncateRunes(ans, 20))
	return verdict
}

// parseSummonVerdict 解析模型的是/否回答。
//
// 只看前 10 个字：模型偶尔会带解释，长文本里出现「是」「否」会误判。
// 「不是」「否」必须先判——它们都含「是」字。
func parseSummonVerdict(ans string) bool {
	head := strings.ToLower(truncateRunes(strings.TrimSpace(ans), 10))
	if head == "" {
		return false // 空回答按否
	}
	for _, no := range []string{"否", "不是", "不算", "无关", "no"} {
		if strings.Contains(head, no) {
			return false
		}
	}
	for _, yes := range []string{"是", "算", "有关", "yes"} {
		if strings.Contains(head, yes) {
			return true
		}
	}
	return false // 解析不了按否：宁可漏激活别误激活
}
