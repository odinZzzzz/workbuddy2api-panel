package qqbot

import (
	"os"
	"path/filepath"
	"testing"
)

// 覆盖写同名 .md 必须让缓存失效——目录 mtime 不变，靠签名里的 size/mtime 兜住。
func TestLoadKBDirReloadOnOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "卡.md")
	if err := os.WriteFile(path, []byte("keys: 甲, 乙\n---\n内容一"), 0o644); err != nil {
		t.Fatal(err)
	}
	e1 := loadKBDir(dir)
	if len(e1) != 1 {
		t.Fatalf("应加载 1 条，实际 %d", len(e1))
	}

	// 覆盖写（同名、内容变长），目录 mtime 不会变
	if err := os.WriteFile(path, []byte("keys: 甲, 乙, 丙\n---\n内容二（更长一些）"), 0o644); err != nil {
		t.Fatal(err)
	}
	e2 := loadKBDir(dir)
	if len(e2) != 1 {
		t.Fatalf("应仍为 1 条，实际 %d", len(e2))
	}
	if len(e2[0].Keys) != 3 {
		t.Errorf("覆盖后应读到 3 个 keys（新内容），实际 %d 个 → 缓存没失效", len(e2[0].Keys))
	}
	if e2[0].Text == e1[0].Text {
		t.Error("覆盖后正文应更新")
	}
}
