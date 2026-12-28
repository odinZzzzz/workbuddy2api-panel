package panel

import (
	"bytes"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAssetWebDirAndGzip(t *testing.T) {
	// WebDir 模式：从磁盘读取（useCache=false），返回磁盘内容
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.css"), []byte("body{color:red}"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New(Config{Version: "test", WebDir: dir})
	rec := httptest.NewRecorder()
	p.styleSheet(rec, httptest.NewRequest(http.MethodGet, "/panel/app.css", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "body{color:red}" {
		t.Errorf("WebDir 读取: %d %q", rec.Code, rec.Body.String())
	}

	// 内置资源 + Accept-Encoding: gzip → 压缩分支
	p2 := New(Config{Version: "test"})
	req := httptest.NewRequest(http.MethodGet, "/panel/app.css", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec2 := httptest.NewRecorder()
	p2.styleSheet(rec2, req)
	if rec2.Code != http.StatusOK || rec2.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("gzip 分支: %d %q", rec2.Code, rec2.Header().Get("Content-Encoding"))
	}
	if rec2.Body.Len() == 0 {
		t.Error("gzip body 不应为空")
	}
}

func TestWithGzipAPIErrorPassthrough(t *testing.T) {
	body := strings.Repeat("x", 4096)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(body))
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panel/api/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	withGzipAPI(h).ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") == "gzip" {
		t.Error("非成功响应不应压缩")
	}
	if rec.Body.String() != body {
		t.Error("非成功响应应原样透传")
	}
}

func TestWithGzipAPIIncompressible(t *testing.T) {
	rnd := rand.New(rand.NewSource(42))
	data := make([]byte, 4096)
	_, _ = rnd.Read(data)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panel/api/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	withGzipAPI(h).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") == "gzip" {
		t.Error("压缩反而更大时应发原文")
	}
	if !bytes.Equal(rec.Body.Bytes(), data) {
		t.Error("高熵内容应原样返回")
	}
}
