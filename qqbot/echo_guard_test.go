package qqbot

import "testing"

func TestIsEchoOfUser(t *testing.T) {
	cases := []struct {
		name   string
		answer string
		user   string
		want   bool
	}{
		{"复读兜底句", "刚才网有点卡，本王没接上话，等下再喊我。", "刚才网有点卡，本王没接上话，等下再喊我。", true},
		{"标点差异也算复读", "网卡怪谁呢！", "网卡怪谁呢", true},
		{"太短不复读", "在线。", "在线", false},
		{"指令式应答不算复读", "在线。", "只回复：在线", false},
		{"正常回复不算", "行，你先说说最想守哪个。", "圈九个点，这哪是搜点", false},
		{"空回复不算", "", "随便说点什么内容", false},
	}
	for _, c := range cases {
		if got := isEchoOfUser(c.answer, c.user); got != c.want {
			t.Errorf("%s: isEchoOfUser=%v want %v", c.name, got, c.want)
		}
	}
}
