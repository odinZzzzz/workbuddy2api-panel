package qqbot

import (
	"log"
	"strings"
)

// chime_in.go —— 唤醒词的语义裁决：**我该不该在这里插一句**。
//
// 为什么不是「是否在叫我」：那个判定太窄。群里说「小八嘎刚才那话挺装」、
// 「M700 改枪码谁有」，都不是在叫它，但它插一句是自然的；反过来两个人聊私事，
// 就算提了它一嘴也不该凑热闹。所以判定的问题应该是**能不能插话**，
// 而不是**有没有叫我**。
//
// 成本控制：只有 gate 的纯规则判不了时才调用（明确召唤直接放行、感叹词直接拒）。

// canChimeIn 返回 true 表示「这句话我可以插」。
//
// 失败一律按 false 处理：群里不缺它这一句，乱插比不说话更烦人。
func (b *Bridge) canChimeIn(recent []string, text string) bool {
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
	sb.WriteString("你在一个 QQ 群里，身份是「")
	sb.WriteString(alias)
	sb.WriteString("」——一条活了很多年的龙：毒舌、傲娇、黏人，说话短。\n")
	sb.WriteString("判断当前这条消息，你**该不该插一句话**。\n\n")
	// 房间最近消息：判断"这句话是接谁的话、聊到哪儿了"必须看前文。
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
	sb.WriteString("该插：\n")
	sb.WriteString("- 在叫它、问它、让它做事\n")
	sb.WriteString("- 聊的东西它能答：三角洲的游戏数据（改枪码/密码/任务/行情/战备）\n")
	sb.WriteString("- 在聊关于它的事，它能接一句（夸它、损它、议论它）\n")
	sb.WriteString("- 有人在问它答得上来的问题\n\n")
	sb.WriteString("不该插：\n")
	sb.WriteString("- 别人的私事、跟它无关的闲聊\n")
	sb.WriteString("- 两个人正常对话，不涉及它\n")
	sb.WriteString("- 纯表情/图片且没文字（看不出在说啥）\n")
	sb.WriteString("- 问题已经有人答了，不需要它再说一遍\n\n")
	sb.WriteString("拿不准就不插——群里不缺它这一句，硬插很烦人。\n\n")
	sb.WriteString("只回一个字：插 或 不插")

	msg, err := b.doChat([]chatMsg{{Role: "user", Content: sb.String()}}, nil)
	if err != nil {
		log.Printf("[qqbot] chime judge 调用失败（按「不插」处理）: %v", err)
		return false
	}
	ans := strings.TrimSpace(msg.Content)
	verdict := parseChimeVerdict(ans)
	log.Printf("[qqbot] chime judge → %v (模型原文 %q)", verdict, truncateRunes(ans, 20))
	return verdict
}

// parseChimeVerdict 解析模型的插/不插回答。
//
// 只看前 10 个字：模型偶尔带解释，长文本里出现关键字会误判。
// 「不插」必须先判——它含「插」字。
func parseChimeVerdict(ans string) bool {
	head := strings.ToLower(truncateRunes(strings.TrimSpace(ans), 10))
	if head == "" {
		return false // 空回答按不插
	}
	for _, no := range []string{"不插", "别插", "不", "否", "no", "skip"} {
		if strings.Contains(head, no) {
			return false
		}
	}
	for _, yes := range []string{"插", "可以", "该说", "yes", "speak"} {
		if strings.Contains(head, yes) {
			return true
		}
	}
	return false // 解析不了按不插
}
