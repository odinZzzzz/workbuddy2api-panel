package qqbot

import "testing"

func TestProactiveEightyPercent(t *testing.T) {
	count := 0
	for i := 0; i < 100; i++ {
		if proactiveRoll(80, i) {
			count++
		}
	}
	if count != 80 {
		t.Fatalf("accepted=%d", count)
	}
	if proactiveRoll(0, 0) || !proactiveRoll(100, 99) {
		t.Fatal("boundaries")
	}
}

func TestProactiveProbabilitySkipsJudge(t *testing.T) {
	c := Default()
	c.ProactiveReplyPercent = 100
	c.ProactiveCooldownSeconds = 0
	c.ProactivePerHour = 0
	g := NewGate()
	d := g.Decide(c, "group:1", "今天的天空颜色很特别", false, func([]string, string) bool { t.Fatal("probability path called model judge"); return false })
	if !d.Allow {
		t.Fatalf("not allowed: %#v", d)
	}
}
