package panel

import (
	"net/http"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

// flight 是并发监控页的专用轻量快照：不返回密钥、请求来源、请求 ID 或完整日志。
// 账号、令牌、模型三段按各自来源计数；recent 只保留前端计算 P50/P95 和渲染所需的字段。
type flightAccountView struct {
	UID           string `json:"uid"`
	Nickname      string `json:"nickname,omitempty"`
	Realm         string `json:"realm,omitempty"`
	InFlight      int    `json:"in_flight"`
	InFlightPeak  int    `json:"in_flight_peak"`
	InFlightLimit int    `json:"in_flight_limit"`
}

type flightTokenView struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	InFlight       int    `json:"in_flight"`
	InFlightPeak   int    `json:"in_flight_peak"`
	MaxConcurrency int    `json:"max_concurrency"`
}

type flightEventView struct {
	Time         time.Time      `json:"time"`
	Model        string         `json:"model,omitempty"`
	Account      string         `json:"account,omitempty"`
	Path         string         `json:"path,omitempty"`
	Status       int            `json:"status"`
	OK           bool           `json:"ok"`
	Outcome      string         `json:"outcome"`
	ErrorCode    string         `json:"error_code,omitempty"`
	PromptTokens int64          `json:"prompt_tokens,omitempty"`
	TTFBMs       int64          `json:"ttfb_ms,omitempty"`
	DurationMs   int64          `json:"duration_ms"`
	Timing       *reqlog.Timing `json:"timing,omitempty"`
}

func (p *Panel) flight(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"accounts":      []flightAccountView{},
		"tokens":        []flightTokenView{},
		"models":        []reqlog.ModelFlight{},
		"recent":        []flightEventView{},
		"inference":     reqlog.Inference{},
		"global_key":    reqlog.Flight{},
		"healthy":       0,
		"total":         0,
		"auth_required": p.apiKey() != "",
	}
	if p.cfg.Pool != nil {
		total, healthy, _, _, _ := p.cfg.Pool.CountsDetailed()
		out["total"], out["healthy"] = total, healthy
		list := p.cfg.Pool.List()
		accounts := make([]flightAccountView, 0, len(list))
		for _, a := range list {
			accounts = append(accounts, flightAccountView{
				UID: a.UID, Nickname: a.Nickname, Realm: a.Realm,
				InFlight: a.InFlight, InFlightPeak: a.InFlightPeak, InFlightLimit: a.InFlightLimit,
			})
		}
		out["accounts"] = accounts
	}
	if p.cfg.Tokens != nil {
		list := p.cfg.Tokens.List()
		tokens := make([]flightTokenView, 0, len(list))
		for _, t := range list {
			current, peak := p.cfg.Tokens.FlightStats(t.ID)
			tokens = append(tokens, flightTokenView{
				ID: t.ID, Name: t.Name, InFlight: current, InFlightPeak: peak, MaxConcurrency: t.MaxConcurrency,
			})
		}
		out["tokens"] = tokens
	}
	if p.cfg.RequestLog != nil {
		snap := p.cfg.RequestLog.Snapshot()
		out["inference"], out["global_key"], out["models"] = snap.Inference, snap.GlobalKey, snap.Models
		rows := make([]flightEventView, 0, len(snap.Recent))
		for _, e := range snap.Recent {
			rows = append(rows, flightEventView{
				Time: e.Time, Model: e.Model, Account: e.Account, Path: e.Path, Status: e.Status,
				OK: e.OK, Outcome: e.Outcome, ErrorCode: e.ErrorCode, PromptTokens: e.PromptTokens,
				TTFBMs: e.TTFBMs, DurationMs: e.DurationMs, Timing: e.Timing,
			})
		}
		out["recent"] = rows
	}
	writeJSON(w, http.StatusOK, out)
}
