package qqbot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminArchiveEnabledSuccess(t *testing.T) {
	msgs := []map[string]any{mkMsg(1, 1000, 10, "第一条"), mkMsg(2, 2000, 11, "第二条")}
	srv := fakeOneBot(t, msgs)
	t.Cleanup(srv.Close)
	a, err := OpenArchive(filepath.Join(t.TempDir(), "a.jsonl"), srv.URL, "", []int64{100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	b := &Bridge{archive: a}

	// adminArchiveSync → 拉取 2 条
	rec := httptest.NewRecorder()
	b.adminArchiveSync(rec, httptest.NewRequest(http.MethodPost, "/admin/api/archive/sync", nil))
	var synced struct {
		OK    bool
		Added int `json:"added"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &synced); err != nil {
		t.Fatalf("sync 响应非 JSON: %v", err)
	}
	if rec.Code != http.StatusOK || !synced.OK || synced.Added != 2 {
		t.Errorf("sync: code=%d resp=%s", rec.Code, rec.Body.String())
	}

	// adminArchive → 全量 2 条
	rec = httptest.NewRecorder()
	b.adminArchive(rec, httptest.NewRequest(http.MethodGet, "/admin/api/archive?limit=10", nil))
	var listed struct {
		OK       bool
		Count    int
		Messages []ArchiveRecord
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("archive 响应非 JSON: %v", err)
	}
	if rec.Code != http.StatusOK || !listed.OK || listed.Count != 2 {
		t.Errorf("archive: code=%d resp=%s", rec.Code, rec.Body.String())
	}

	// q 过滤 → 只命中「第二条」
	rec = httptest.NewRecorder()
	b.adminArchive(rec, httptest.NewRequest(http.MethodGet, "/admin/api/archive?q="+url.QueryEscape("第二条"), nil))
	listed = struct {
		OK       bool
		Count    int
		Messages []ArchiveRecord
	}{}
	_ = json.Unmarshal(rec.Body.Bytes(), &listed)
	if listed.Count != 1 {
		t.Errorf("q 过滤应命中 1 条: %s", rec.Body.String())
	}

	// adminArchiveStats → 200 含 ok:true
	rec = httptest.NewRecorder()
	b.adminArchiveStats(rec, httptest.NewRequest(http.MethodGet, "/admin/api/archive/stats", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("stats: code=%d resp=%s", rec.Code, rec.Body.String())
	}
}
