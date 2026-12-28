package qqbot

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// adminScoreRun 立即给最近若干条回复判分（已评过的跳过）。
func (b *Bridge) adminScoreRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	limit := 0
	if v := r.URL.Query().Get("n"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	res, err := b.RunReplyScoring(limit)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(res)
}

// adminScoreTrend 返回按天聚合的评分趋势。
func (b *Bridge) adminScoreTrend(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	_ = json.NewEncoder(w).Encode(b.scoringTrend(days))
}
