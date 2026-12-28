package panel

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// cockpitImportStub 假上游：签到/余额/注册/trial 一律 200 code=0。
func cockpitImportStub(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/get-user-resource") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CycleCapacitySize":1000,"CycleCapacityRemain":777}]}}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newImportPanel(t *testing.T, srv *httptest.Server, authDir string) (*Panel, *pool.Pool) {
	t.Helper()
	p := pool.New("")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	return New(Config{Version: "test", Pool: p, Upstream: up, AuthDir: authDir}), p
}

// cockpitImportReq 构造带（或不带）file 字段的 multipart 请求。
func cockpitImportReq(t *testing.T, content []byte, withFile bool) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if withFile {
		fw, err := mw.CreateFormFile("file", "cockpit.json")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/panel/api/import/cockpit", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r
}

// TestImportCockpitSuccess 正常导入：CN + global 两类账号都进池并落盘凭证。
func TestImportCockpitSuccess(t *testing.T) {
	srv := cockpitImportStub(t)
	dir := t.TempDir()
	p, pl := newImportPanel(t, srv, dir)

	accounts := []map[string]any{
		{"id": "cn-1", "uid": "uid-cn-1", "nickname": "小明", "access_token": "at-cn", "refresh_token": "rt-cn", "expires_at": int64(1893456000000), "domain": "www.workbuddy.cn"},
		{"id": "gl-1", "uid": "uid-gl-1", "email": "gl@example.com", "access_token": "at-gl", "refresh_token": "rt-gl", "domain": "workbuddy.ai"},
	}
	raw, _ := json.Marshal(accounts)
	rec := httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, raw, true))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["ok"] != true || m["total"].(float64) != 2 || m["imported"].(float64) != 2 || m["skipped"].(float64) != 0 {
		t.Fatalf("unexpected response: %v", m)
	}
	for _, uid := range []string{"uid-cn-1", "uid-gl-1"} {
		if _, ok := pl.Status(uid); !ok {
			t.Errorf("pool 里找不到导入的账号 %s", uid)
		}
		if _, err := os.Stat(filepath.Join(dir, "workbuddy-"+uid+".json")); err != nil {
			t.Errorf("凭证文件未落盘 %s: %v", uid, err)
		}
	}
}

// TestImportCockpitSkipsInvalidAccounts 缺字段 / uid 非法 → skipped 并列出原因；合法项照常导入。
func TestImportCockpitSkipsInvalidAccounts(t *testing.T) {
	srv := cockpitImportStub(t)
	p, pl := newImportPanel(t, srv, t.TempDir())
	accounts := []map[string]any{
		{"id": "missing", "uid": "uid-missing"},                                               // 缺 token
		{"id": "bad-uid", "uid": "bad uid/../x", "access_token": "at", "refresh_token": "rt"}, // uid 非法
		{"id": "ok", "uid": "uid-ok-1", "access_token": "at", "refresh_token": "rt"},
	}
	raw, _ := json.Marshal(accounts)
	rec := httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, raw, true))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := decodeBody(t, rec)
	if m["total"].(float64) != 3 || m["imported"].(float64) != 1 || m["skipped"].(float64) != 2 {
		t.Fatalf("unexpected counts: %v", m)
	}
	errs, _ := m["errors"].([]any)
	if len(errs) != 2 {
		t.Fatalf("errors=%v", m["errors"])
	}
	joined := rec.Body.String()
	for _, want := range []string{"missing required fields", "invalid uid"} {
		if !strings.Contains(joined, want) {
			t.Errorf("错误信息缺 %q: %s", want, joined)
		}
	}
	if _, ok := pl.Status("uid-ok-1"); !ok {
		t.Error("合法账号应已导入")
	}
	if _, ok := pl.Status("bad uid/../x"); ok {
		t.Error("非法 uid 不应进入池")
	}
}

// TestImportCockpitBadRequests 覆盖 400/413 各错误分支。
func TestImportCockpitBadRequests(t *testing.T) {
	srv := cockpitImportStub(t)
	p, _ := newImportPanel(t, srv, t.TempDir())

	// 非 multipart
	rec := httptest.NewRecorder()
	p.importCockpit(rec, httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("非 multipart 应 400，got %d", rec.Code)
	}

	// 缺 file 字段
	rec = httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, nil, false))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "missing file field") {
		t.Errorf("缺 file 字段应 400，got %d %s", rec.Code, rec.Body.String())
	}

	// 非法 JSON
	rec = httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, []byte("{not json"), true))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid json") {
		t.Errorf("非法 JSON 应 400，got %d %s", rec.Code, rec.Body.String())
	}

	// 空数组
	rec = httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, []byte("[]"), true))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "empty accounts array") {
		t.Errorf("空数组应 400，got %d %s", rec.Code, rec.Body.String())
	}

	// 超过 32MB 上限
	big := bytes.Repeat([]byte("a"), (32<<20)+1)
	rec = httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, big, true))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("超大文件应 413，got %d", rec.Code)
	}
}

// TestImportCockpitSaveFailureSkipped 凭证落盘失败 → 计 skipped、不进账号池。
func TestImportCockpitSaveFailureSkipped(t *testing.T) {
	srv := cockpitImportStub(t)
	notADir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, pl := newImportPanel(t, srv, notADir) // AuthDir 指向普通文件 → SaveAtomic 必失败
	accounts := []map[string]any{
		{"id": "ok", "uid": "uid-save-fail", "access_token": "at", "refresh_token": "rt"},
	}
	raw, _ := json.Marshal(accounts)
	rec := httptest.NewRecorder()
	p.importCockpit(rec, cockpitImportReq(t, raw, true))
	m := decodeBody(t, rec)
	if m["imported"].(float64) != 0 || m["skipped"].(float64) != 1 {
		t.Fatalf("落盘失败应 skipped: %v", m)
	}
	if !strings.Contains(rec.Body.String(), "save auth failed") {
		t.Errorf("应带 save auth failed: %s", rec.Body.String())
	}
	if _, ok := pl.Status("uid-save-fail"); ok {
		t.Error("落盘失败的账号不应进入池")
	}
}
