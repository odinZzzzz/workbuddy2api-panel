package qqbot

import (
	"strings"
	"testing"
	"time"
)

func TestMeihuaTextAndHelpers(t *testing.T) {
	ts := time.Date(2026, 12, 28, 10, 0, 0, 0, time.Local)
	r := MeihuaByText("  问事业  ", ts)
	if !strings.Contains(r.Method, "字数起卦") {
		t.Errorf("Method=%q", r.Method)
	}
	if got, want := r.TrigramPair(), r.Upper.Name+"上"+r.Lower.Name+"下"; got != want {
		t.Errorf("TrigramPair=%q want %q", got, want)
	}

	// 空问题 → 回落时间起卦
	r2 := MeihuaByText("   ", ts)
	if !strings.Contains(r2.Method, "时间起卦") {
		t.Errorf("空问题应回落时间起卦: %q", r2.Method)
	}

	if shortOf("天泽履") != shortHexName("天泽履") {
		t.Error("shortOf 应等于 shortHexName")
	}

	lines := [6]bool{true, false, true, false, true, false}
	s := asciiHexagram(lines, 3)
	if !strings.Contains(s, "———") || !strings.Contains(s, "— —") || !strings.Contains(s, "← 动") {
		t.Errorf("asciiHexagram=%q", s)
	}

	sum := meihuaSummary(r)
	if !strings.Contains(sum, r.Method) || !strings.Contains(sum, "本卦") || !strings.Contains(sum, "互卦") {
		t.Errorf("meihuaSummary=%s", sum)
	}
}
