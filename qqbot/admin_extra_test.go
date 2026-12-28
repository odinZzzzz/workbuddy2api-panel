package qqbot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newAdminTestBridge(t *testing.T) *Bridge {
	t.Helper()
	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchiveEnabled = false
	cfg.ArchivePath = ""
	return New(cfg)
}

func TestAdminSaveConfigPatch(t *testing.T) {
	b := newAdminTestBridge(t)
	path := filepath.Join(t.TempDir(), "qqbot.json")
	b.SetConfigPath(path)

	// 非法 JSON → 400
	rec := httptest.NewRecorder()
	b.adminSaveConfig(rec, httptest.NewRequest(http.MethodPost, "/admin/api/config", strings.NewReader("{bad")))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("非法 JSON 应 400: %d", rec.Code)
	}

	// 空 patch → 400
	rec = httptest.NewRecorder()
	b.adminSaveConfig(rec, httptest.NewRequest(http.MethodPost, "/admin/api/config", strings.NewReader("{}")))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("空 patch 应 400: %d", rec.Code)
	}

	// 合法 patch：rate_per_minute 生效；未知键忽略；model 为空时保留旧值
	rec = httptest.NewRecorder()
	b.adminSaveConfig(rec, httptest.NewRequest(http.MethodPost, "/admin/api/config",
		strings.NewReader(`{"rate_per_minute":42,"unknown_key":1,"model":""}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("patch 保存: %d %s", rec.Code, rec.Body.String())
	}
	got := b.cfg()
	if got.RatePerMinute != 42 {
		t.Errorf("rate_per_minute 未生效: %d", got.RatePerMinute)
	}
	if got.Model == "" {
		t.Error("model 不应被清空")
	}

	// 配置文件已落盘
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("配置文件未写出: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("配置文件非法 JSON: %v", err)
	}
	if int(m["rate_per_minute"].(float64)) != 42 {
		t.Errorf("落盘 rate=%v", m["rate_per_minute"])
	}
}

func TestAdminForget(t *testing.T) {
	b := newAdminTestBridge(t)

	rec := httptest.NewRecorder()
	b.adminForget(rec, httptest.NewRequest(http.MethodPost, "/admin/api/memory/forget", strings.NewReader("not json")))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("非法 body 应 400: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	b.adminForget(rec, httptest.NewRequest(http.MethodPost, "/admin/api/memory/forget", strings.NewReader(`{"uid":0}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("uid=0 应 400: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	b.adminForget(rec, httptest.NewRequest(http.MethodPost, "/admin/api/memory/forget", strings.NewReader(`{"uid":123}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("正常 forget: %d %s", rec.Code, rec.Body.String())
	}
}

func TestStartAdminGuards(t *testing.T) {
	b := newAdminTestBridge(t)
	if err := b.StartAdmin(); err != nil {
		t.Errorf("AdminListen 为空应 nil: %v", err)
	}

	cfg := Default()
	cfg.MemoryFile = ""
	cfg.ArchiveEnabled = false
	cfg.ArchivePath = ""
	cfg.AdminListen = "0.0.0.0:0"
	cfg.AdminToken = ""
	b2 := New(cfg)
	if err := b2.StartAdmin(); err == nil {
		t.Error("非回环监听且无 admin_token 应拒绝启动")
	}
}

func TestAdminPageAndArchiveDisabled(t *testing.T) {
	b := newAdminTestBridge(t)
	rec := httptest.NewRecorder()
	b.adminPage(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("adminPage: %d len=%d", rec.Code, rec.Body.Len())
	}

	zero := &Bridge{}
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"archive": zero.adminArchive, "stats": zero.adminArchiveStats, "sync": zero.adminArchiveSync,
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/admin/api/x", nil))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s nil archive 应 501: %d", name, rec.Code)
		}
	}
}
