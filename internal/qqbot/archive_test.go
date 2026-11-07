package qqbot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeOneBot 造一个假的 OneBot 历史接口。
func fakeOneBot(t *testing.T, msgs []map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get_group_msg_history" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":  "ok",
			"retcode": 0,
			"data":    map[string]any{"messages": msgs},
		})
	}))
}

func mkMsg(id int64, ts int64, uid int64, text string) map[string]any {
	return map[string]any{
		"message_id":  id,
		"time":        ts,
		"group_id":    int64(100),
		"user_id":     uid,
		"raw_message": text,
		"sender":      map[string]any{"nickname": fmt.Sprintf("u%d", uid)},
	}
}

// Sync：拉取 → 归档 → 重复拉不重复存。
func TestArchiveSyncDedup(t *testing.T) {
	msgs := []map[string]any{
		mkMsg(1, 1000, 10, "第一条"),
		mkMsg(2, 2000, 11, "第二条"),
	}
	srv := fakeOneBot(t, msgs)
	defer srv.Close()

	dir := t.TempDir()
	a, err := OpenArchive(filepath.Join(dir, "a.jsonl"), srv.URL, "", []int64{100})
	if err != nil {
		t.Fatal(err)
	}
	n, err := a.Sync()
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if n != 2 {
		t.Errorf("首次应归档 2 条，实际 %d", n)
	}
	// 再拉一次：同样两条，不该重复
	n2, err := a.Sync()
	if err != nil {
		t.Fatalf("第二次 Sync: %v", err)
	}
	if n2 != 0 {
		t.Errorf("重复拉取不应新增，实际 %d", n2)
	}
	if got := a.Count(); got != 2 {
		t.Errorf("总数应 2，实际 %d", got)
	}
}

// 落盘后重新打开：索引与记录都能恢复（JSONL 只追加不重写）。
func TestArchiveReloadFromDisk(t *testing.T) {
	msgs := []map[string]any{
		mkMsg(1, 1000, 10, "甲"),
		mkMsg(2, 2000, 11, "乙"),
		mkMsg(3, 3000, 10, "丙"),
	}
	srv := fakeOneBot(t, msgs)
	defer srv.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	a, err := OpenArchive(path, srv.URL, "", []int64{100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Sync(); err != nil {
		t.Fatal(err)
	}

	// 重新打开（模拟进程重启）
	b, err := OpenArchive(path, srv.URL, "", []int64{100})
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Count(); got != 3 {
		t.Errorf("重启后应恢复 3 条，实际 %d", got)
	}
	// 重启后再拉同一批：应全部被去重
	n, err := b.Sync()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("重启后重复拉取不应新增，实际 %d", n)
	}
}

// 坏行不能让整个归档打不开（只增日志的容错）。
func TestArchiveLoadSkipsBadLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	content := `{"message_id":1,"time":1000,"user_id":10,"text":"好的"}
这不是 JSON
{"message_id":2,"time":2000,"user_id":11,"text":"也行"}

`
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
	a, err := OpenArchive(path, "", "", nil)
	if err != nil {
		t.Fatalf("坏行不该导致打开失败: %v", err)
	}
	if got := a.Count(); got != 2 {
		t.Errorf("应恢复 2 条（跳过坏行），实际 %d", got)
	}
}

// Query：关键词 / 用户 / 时间范围 / limit，且从新到旧。
func TestArchiveQuery(t *testing.T) {
	a, err := OpenArchive("", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	recs := []ArchiveRecord{
		{MessageID: 1, Time: 1000, GroupID: 100, UserID: 10, Text: "今天改枪码有吗"},
		{MessageID: 2, Time: 2000, GroupID: 100, UserID: 11, Text: "S12任务做到哪了"},
		{MessageID: 3, Time: 3000, GroupID: 200, UserID: 10, Text: "改枪码发我"},
		{MessageID: 4, Time: 4000, GroupID: 100, UserID: 10, Text: "闲聊一句"},
	}
	a.appendRecords(recs)

	// 关键词（不区分大小写）
	got := a.Query(ArchiveQuery{Keyword: "改枪码"})
	if len(got) != 2 {
		t.Fatalf("关键词应命中 2 条，实际 %d", len(got))
	}
	if got[0].MessageID != 3 {
		t.Errorf("应从新到旧（首条 id=3），实际 %d", got[0].MessageID)
	}

	// 按人
	if got := a.Query(ArchiveQuery{UserID: 10}); len(got) != 3 {
		t.Errorf("用户 10 应有 3 条，实际 %d", len(got))
	}
	// 按群
	if got := a.Query(ArchiveQuery{GroupID: 100}); len(got) != 3 {
		t.Errorf("群 100 应有 3 条，实际 %d", len(got))
	}
	// 时间范围
	if got := a.Query(ArchiveQuery{Since: 2000, Until: 3000}); len(got) != 2 {
		t.Errorf("时间窗应有 2 条，实际 %d", len(got))
	}
	// limit
	if got := a.Query(ArchiveQuery{Limit: 2}); len(got) != 2 {
		t.Errorf("limit=2 应返回 2 条，实际 %d", len(got))
	}
	// 默认 limit 50
	if got := a.Query(ArchiveQuery{}); len(got) != 4 {
		t.Errorf("无条件应返回全部 4 条，实际 %d", len(got))
	}
}

// Stats：总量、时间范围、按群分布。
func TestArchiveStats(t *testing.T) {
	a, err := OpenArchive("", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.appendRecords([]ArchiveRecord{
		{MessageID: 1, Time: 1000, GroupID: 100, UserID: 10, Text: "a"},
		{MessageID: 2, Time: 2000, GroupID: 100, UserID: 11, Text: "b"},
		{MessageID: 3, Time: 3000, GroupID: 200, UserID: 10, Text: "c"},
	})
	st := a.Stats()
	if st["count"] != 3 {
		t.Errorf("count = %v, want 3", st["count"])
	}
	if st["first_ts"] != int64(1000) || st["last_ts"] != int64(3000) {
		t.Errorf("时间范围 = %v~%v", st["first_ts"], st["last_ts"])
	}
	byGroup, _ := st["by_group"].(map[int64]int)
	if byGroup[100] != 2 || byGroup[200] != 1 {
		t.Errorf("按群分布 = %v", byGroup)
	}
}

// OneBot 不可达时 Sync 返回错误但不 panic，也不写脏数据。
func TestArchiveSyncBackendDown(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenArchive(filepath.Join(dir, "a.jsonl"), "http://127.0.0.1:1", "", []int64{100})
	if err != nil {
		t.Fatal(err)
	}
	n, err := a.Sync()
	if err == nil {
		t.Error("后端不可达应返回错误")
	}
	if n != 0 || a.Count() != 0 {
		t.Errorf("失败时不该归档任何数据，added=%d count=%d", n, a.Count())
	}
	if st := a.Stats(); st["last_err"] == "" {
		t.Error("Stats 应记录 last_err 便于排查")
	}
	_ = time.Now
}
