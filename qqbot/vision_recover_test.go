package qqbot

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQQCacheInlineAndBoundary(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a.png")
	raw, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a3ioAAAAASUVORK5CYII=")
	os.WriteFile(p, raw, 0600)
	if !strings.HasPrefix(qqCachedImage(p, root), "data:image/png;base64,") {
		t.Fatal("cache failed")
	}
	outside := filepath.Join(t.TempDir(), "b.png")
	os.WriteFile(outside, raw, 0600)
	if qqCachedImage(outside, root) != "" {
		t.Fatal("path escape")
	}
	os.WriteFile(p, []byte("not an image"), 0600)
	if qqCachedImage(p, root) != "" {
		t.Fatal("invalid image accepted")
	}
	if imagesRecoverableWithoutRefetch([]chatMsg{{ImageURLs: []string{"https://example.com/a.png"}}}) {
		t.Fatal("remote image blindly replayed")
	}
}
