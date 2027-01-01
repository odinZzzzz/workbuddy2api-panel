package panel

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// requestlog_download.go —— 请求归档的下载与可用日期查询。
//
// 为什么需要：归档是 JSONL，此前只能 ssh 上服务器翻。面板「运行日志」已经有查询，
// 但完整原始归档（含全部字段）只有文件里有；下载出来才能本地 grep / 喂给脚本。
//
// 安全：day 参数严格按 YYYY-MM-DD 校验后再拼路径——文件名直接来自用户输入，
// 不做校验就是路径穿越（../../etc/passwd）。

// archiveDayPattern 归档文件名的日期形态。
func validArchiveDay(day string) bool {
	if len(day) != 10 {
		return false
	}
	if _, err := time.Parse("2006-01-02", day); err != nil {
		return false
	}
	return true
}

type archivePart struct {
	name string
	seq  int
}

// parseArchiveFileName 解析 requests-YYYY-MM-DD[.N].jsonl；返回日期与轮转序号。
func parseArchiveFileName(name string) (day string, seq int, ok bool) {
	if !strings.HasPrefix(name, "requests-") || !strings.HasSuffix(name, ".jsonl") {
		return "", 0, false
	}
	stem := strings.TrimSuffix(strings.TrimPrefix(name, "requests-"), ".jsonl")
	day = stem
	if i := strings.LastIndex(stem, "."); i > 0 {
		n, err := strconv.Atoi(stem[i+1:])
		if err != nil || n < 0 {
			return "", 0, false
		}
		day, seq = stem[:i], n
	}
	if !validArchiveDay(day) {
		return "", 0, false
	}
	return day, seq, true
}

// archivePartsForDay 返回某天按轮转序号升序排列的全部分片（基准文件 seq=0）。
func archivePartsForDay(dir, day string) []archivePart {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	parts := make([]archivePart, 0, 4)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		d, seq, ok := parseArchiveFileName(e.Name())
		if ok && d == day {
			parts = append(parts, archivePart{name: e.Name(), seq: seq})
		}
	}
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].seq == parts[j].seq {
			return parts[i].name < parts[j].name
		}
		return parts[i].seq < parts[j].seq
	})
	return parts
}

// archiveDays 返回目录下出现过的全部日期（升序去重；只剩轮转分片也算）。
func archiveDays(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	set := make(map[string]struct{})
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if d, _, ok := parseArchiveFileName(e.Name()); ok {
			set[d] = struct{}{}
		}
	}
	days := make([]string, 0, len(set))
	for d := range set {
		days = append(days, d)
	}
	sort.Strings(days)
	return days
}

// requestLogsDays GET /panel/api/request_logs/days
//
// 返回归档目录下已有的日期（升序），供前端做日期选择。目录不存在时返回空列表。
func (p *Panel) requestLogsDays(w http.ResponseWriter, r *http.Request) {
	dir := ""
	if p.cfg.RequestLog != nil {
		dir = p.cfg.RequestLog.ArchiveDir()
	}
	if dir == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": false, "days": []string{}})
		return
	}
	days := archiveDays(dir)
	if days == nil {
		days = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": true, "days": days})
}

// requestLogsDownload GET /panel/api/request_logs/download?day=YYYY-MM-DD
//
// 不给 day 时下载当天（服务器本地时区）。文件不存在时回 404 并提示可用日期，
// 而不是空响应——"下载了一个空文件"比"明确的 404"更难排查。
func (p *Panel) requestLogsDownload(w http.ResponseWriter, r *http.Request) {
	dir := ""
	if p.cfg.RequestLog != nil {
		dir = p.cfg.RequestLog.ArchiveDir()
	}
	if dir == "" {
		writeErr(w, http.StatusNotImplemented, "request archive is disabled (logging.request_archive_enabled=false)")
		return
	}
	day := strings.TrimSpace(r.URL.Query().Get("day"))
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	if !validArchiveDay(day) {
		writeErr(w, http.StatusBadRequest, "day 需要 YYYY-MM-DD（示例 2026-10-30）")
		return
	}
	parts := archivePartsForDay(dir, day)
	if len(parts) == 0 {
		// 列出可用日期，省掉用户再点一次"有哪些"
		avail := ""
		if days := archiveDays(dir); len(days) > 0 {
			avail = "；可用日期：" + strings.Join(days, ", ")
		}
		writeErr(w, http.StatusNotFound, "该日期没有归档文件："+day+avail)
		return
	}
	files := make([]*os.File, 0, len(parts))
	closeFiles := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	defer closeFiles()
	for _, part := range parts {
		f, err := os.Open(filepath.Join(dir, part.name))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "open archive: "+err.Error())
			return
		}
		files = append(files, f)
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"requests-%s.jsonl\"", day))
	if len(files) == 1 {
		stat, err := files[0].Stat()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "stat archive: "+err.Error())
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
	}
	w.WriteHeader(http.StatusOK)
	buf := make([]byte, 64*1024)
	for _, f := range files {
		if _, err := io.CopyBuffer(w, f, buf); err != nil {
			return
		}
	}
}
