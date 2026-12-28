package qqbot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteSolutionToDirSearchable(t *testing.T) {
	dir := t.TempDir()
	path, err := writeSolutionToDir(dir, "抖音下载\nkeys: 伪造", "步骤一\n执行导出")
	if err != nil {
		t.Fatalf("写卡片失败: %v", err)
	}
	if !strings.HasSuffix(path, ".md") {
		t.Fatalf("应生成 md 卡片: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	firstLine := strings.SplitN(string(raw), "\n", 2)[0]
	if !strings.HasPrefix(firstLine, "keys: ") {
		t.Fatalf("首行必须是 keys:，实际 %q", firstLine)
	}
	if strings.ContainsAny(firstLine, "\r\n") {
		t.Fatalf("名称换行注入到了 keys 首行: %q", firstLine)
	}
	if !strings.Contains(firstLine, "抖音下载") {
		t.Fatalf("名称没有进入检索关键词: %q", firstLine)
	}

	entries := loadKBDir(dir)
	if len(entries) != 1 {
		t.Fatalf("loadKBDir 读到 %d 张卡，期望 1", len(entries))
	}
	hits := matchKBIn(entries, "怎么用抖音下载", 3)
	if len(hits) != 1 || !strings.Contains(hits[0].Text, "步骤一") {
		t.Fatalf("写出后无法检索回来: %#v", hits)
	}

	if _, err := writeSolutionToDir(dir, "空正文", " \n\t "); err == nil {
		t.Fatal("空 body 应被拒绝")
	}
}

func TestRememberSolutionUsesConfiguredKBDir(t *testing.T) {
	kbDir := filepath.Join(t.TempDir(), "configured-kb")
	b := newToolTestBridgeWith(t, func(cfg *Config) {
		cfg.KBDir = kbDir
	})
	out, err := callTool(t, b, &Event{}, "remember_solution", map[string]any{
		"name": "快捷导出",
		"body": "先运行导出脚本，再检查输出目录。",
	})
	if err != nil {
		t.Fatalf("remember_solution 失败: %v", err)
	}
	if !strings.Contains(out, kbDir) {
		t.Fatalf("工具返回路径没指向配置目录 %q: %s", kbDir, out)
	}
	files, err := os.ReadDir(kbDir)
	if err != nil {
		t.Fatalf("配置目录没有落盘: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("配置目录文件数=%d，期望 1", len(files))
	}
	entries := loadKBDir(kbDir)
	hits := matchKBIn(entries, "快捷导出怎么做", 3)
	if len(hits) != 1 || !strings.Contains(hits[0].Text, "导出脚本") {
		t.Fatalf("按配置目录写出的卡无法检索: %#v", hits)
	}
}
