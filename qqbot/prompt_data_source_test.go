package qqbot

import (
	"strings"
	"testing"
)

// 数据类必须点明出处；这条规则被误删后回复会变成"甩数字不说来源"，
// 判分也会失去依据，所以钉一条断言。
func TestLayoutGuideRequiresDataSource(t *testing.T) {
	if !strings.Contains(layoutGuide, "【数据来源】") {
		t.Fatal("layoutGuide 缺少【数据来源】规则")
	}
	for _, want := range []string{"今日密码卡", "改枪码库", "没有出处就不许给数字"} {
		if !strings.Contains(layoutGuide, want) {
			t.Errorf("数据来源规则缺少要点 %q", want)
		}
	}
	// 判分侧同样要检查出处，否则提示词要求与评分脱节。
	if !strings.Contains(scoreJudgePrompt, "点明出处") {
		t.Fatal("scoreJudgePrompt 未把出处纳入 V 评分")
	}
}
