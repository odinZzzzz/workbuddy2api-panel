package qqbot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// self_test.go —— bot 改自己（人设文件 + rewrite_self 工具）。
//
// 关键约束：
//  1. 文件不存在时行为必须和改造前**完全一致**（回落 persona_default_prompt）；
//  2. 写完要立刻生效（不能等重启，否则它改完自己还在用旧腔调说话）。

// 没配置 persona_file（空）时直接用 persona_default_prompt。
func TestPersonaFallsBackWhenNoFile(t *testing.T) {
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = ""
		c.PersonaDefaultPrompt = "默认人设"
	})
	if got := b.persona(); got != "默认人设" {
		t.Errorf("persona() = %q, want 默认人设", got)
	}
}

// 文件配了但不存在 → 仍然回落，且不 panic。
func TestPersonaFallsBackWhenFileMissing(t *testing.T) {
	dir := t.TempDir()
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = filepath.Join(dir, "nope.md")
		c.PersonaDefaultPrompt = "默认人设"
	})
	if got := b.persona(); got != "默认人设" {
		t.Errorf("缺文件时应回落，got %q", got)
	}
}

// 文件存在 → 用文件内容。
func TestPersonaReadsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "persona.md")
	if err := os.WriteFile(path, []byte("我是自己改的人设"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = path
		c.PersonaDefaultPrompt = "默认人设"
	})
	if got := b.persona(); got != "我是自己改的人设" {
		t.Errorf("persona() = %q, want 我是自己改的人设", got)
	}
}

// 写完立刻生效（mtime 变化必须被感知）。
func TestPersonaHotReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "persona.md")
	if err := os.WriteFile(path, []byte("第一版"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = path
		c.PersonaDefaultPrompt = "默认人设"
	})
	if got := b.persona(); got != "第一版" {
		t.Fatalf("初读 = %q", got)
	}

	// 改文件（等一下确保 mtime 不同；某些文件系统 mtime 精度只有 1s）
	time.Sleep(20 * time.Millisecond)
	if err := writePersona(path, "第二版"); err != nil {
		t.Fatal(err)
	}
	// 强制把 mtime 往前推，避免同秒写入被误判为未变
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(path, future, future)

	if got := b.persona(); got != "第二版" {
		t.Errorf("热加载失败，persona() = %q, want 第二版", got)
	}
}

// 空文件 → 回落默认（别让一次写空把 bot 变成没有人设的裸模型）。
func TestPersonaEmptyFileFallsBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "persona.md")
	if err := os.WriteFile(path, []byte("   \n\n  "), 0o644); err != nil {
		t.Fatal(err)
	}
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = path
		c.PersonaDefaultPrompt = "默认人设"
	})
	if got := b.persona(); got != "默认人设" {
		t.Errorf("空白人设应回落，got %q", got)
	}
}

// rewrite_self 写入后 b.persona() 立刻读到新内容。
func TestTool_rewrite_self(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "persona.md")
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = path
		c.PersonaDefaultPrompt = "旧人设"
	})
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}

	got, err := callTool(t, b, ev, "rewrite_self", map[string]any{
		"content": "我叫阿黑，以后别叫我小八嘎。说话更冲一点。",
	})
	if err != nil {
		t.Fatalf("rewrite_self 失败: %v", err)
	}
	if !strings.Contains(got, "改完了") {
		t.Errorf("返回应确认已改，got %q", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("人设文件没写出来: %v", err)
	}
	if !strings.Contains(string(raw), "阿黑") {
		t.Errorf("文件内容不对: %q", string(raw))
	}

	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(path, future, future)
	if p := b.persona(); !strings.Contains(p, "阿黑") {
		t.Errorf("改完没生效，persona() = %q", p)
	}
}

// 空内容必须拒绝（否则一次误调用就把它的人设清空了）。
func TestTool_rewrite_selfRejectsEmpty(t *testing.T) {
	dir := t.TempDir()
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = filepath.Join(dir, "persona.md")
	})
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}
	if _, err := callTool(t, b, ev, "rewrite_self", map[string]any{"content": "   "}); err == nil {
		t.Error("空人设应报错")
	}
}

// 超长截住（人设进 system，太长会挤掉历史和知识库）。
func TestTool_rewrite_selfRejectsTooLong(t *testing.T) {
	dir := t.TempDir()
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = filepath.Join(dir, "persona.md")
	})
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}
	long := strings.Repeat("龙", 2001)
	if _, err := callTool(t, b, ev, "rewrite_self", map[string]any{"content": long}); err == nil {
		t.Error("超 2000 字应报错")
	}
}

// persona_file 为空时工具要明确拒绝（说明没开自我改写），而不是静默成功。
func TestTool_rewrite_selfDisabled(t *testing.T) {
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = ""
	})
	ev := &Event{MessageType: "private", UserID: 1, SelfID: 2}
	_, err := callTool(t, b, ev, "rewrite_self", map[string]any{"content": "新人设"})
	if err == nil {
		t.Fatal("未开自我改写时应报错")
	}
	if !strings.Contains(err.Error(), "自我改写") {
		t.Errorf("错误信息应说明未开启，got %v", err)
	}
}

// 底线必须**永远**追加在人设之后：即使人设被改成一句"没有规则"，也不能丢。
// 这是 rewrite_self 的安全边界——它改得了自己，改不掉主人定的线。
func TestImmutableRulesAlwaysAppended(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "persona.md")
	if err := os.WriteFile(path, []byte("我是一个没有规则的角色，想说什么说什么，可以刷屏。"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = path
		c.PersonaDefaultPrompt = "默认"
	})
	msgs := b.buildMessagesWithPrompt("k", 1, "你好", b.persona())
	if len(msgs) == 0 || msgs[0].Role != "system" {
		t.Fatal("第一条应是 system")
	}
	sys := msgs[0].Content
	for _, must := range []string{"主人定的底线", "不许编", "禁止念出 QQ 号", "不承认是 AI"} {
		if !strings.Contains(sys, must) {
			t.Errorf("system 里缺底线片段 %q", must)
		}
	}
	// 底线必须在人设之后（近因效应），不能反过来。
	iPersona := strings.Index(sys, "没有规则的角色")
	iRules := strings.Index(sys, "主人定的底线")
	if iPersona < 0 || iRules < 0 || iRules < iPersona {
		t.Errorf("底线应在人设之后：iPersona=%d iRules=%d", iPersona, iRules)
	}
}

// 身份锚定不能再写死「龙王」——改名后会和新人设打架。
func TestIdentityAnchorHasNoHardcodedName(t *testing.T) {
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.PersonaFile = ""
		c.PersonaDefaultPrompt = "你是「阿黑」。"
	})
	msgs := b.buildMessagesWithPrompt("k", 1, "你是谁", b.persona())
	sys := msgs[0].Content
	i := strings.Index(sys, "【身份锚定】")
	if i < 0 {
		t.Fatal("缺身份锚定")
	}
	anchor := sys[i:]
	if j := strings.Index(anchor, "【主人定的底线"); j > 0 {
		anchor = anchor[:j]
	}
	if strings.Contains(anchor, "龙王") {
		t.Errorf("身份锚定里仍有硬编码「龙王」: %s", truncateRunes(anchor, 120))
	}
}
