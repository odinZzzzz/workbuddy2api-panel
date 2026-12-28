package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/tokenstore"
)

func TestFlightCompactSnapshotAndAuth(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", Nickname: "nick", AccessToken: "at", ExpiresAt: 9999999999})
	p.SetMaxInFlight(2)
	if !p.Acquire("u1") {
		t.Fatal("pre-acquire failed")
	}
	defer p.Release("u1")
	store, err := tokenstore.Open(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tok, err := store.Create("child", 0, time.Time{}, nil, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.Acquire(tok.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	log := reqlog.New(reqlog.Config{})
	defer log.Close()
	pn := New(Config{Version: "test", APIKey: "admin", Pool: p, Tokens: store, RequestLog: log})

	log.Begin()
	lease := log.StartModel("cn:test", false)
	lease.Waiting()
	lease.FirstFrame()
	lease.EndAttempt()
	lease.Release()
	gen := int64(300)
	log.Record(reqlog.Event{
		Time: time.Now(), RequestID: "req-private-id", Path: "/v1/chat/completions", Account: "nick(u1)",
		Model: "cn:test", Status: 200, OK: true, Outcome: reqlog.OutcomeSuccess, DurationMs: 340, TTFBMs: 300,
		PromptTokens: 310000, Timing: &reqlog.Timing{GatewayMs: 15, UpstreamMs: 285, HeadersMs: 200, GenerationMs: &gen},
		ClientIP: "203.0.113.7", UserAgent: "private-ua",
	})

	call := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/panel/api/flight", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing admin key: HTTP %d", rec.Code)
	}
	if rec := call(tok.Key); rec.Code != http.StatusUnauthorized {
		t.Fatalf("child key must not access admin flight view: HTTP %d", rec.Code)
	}
	rec := call("admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("flight: HTTP %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"req-private-id", "203.0.113.7", "private-ua", tok.Key} {
		if strings.Contains(body, secret) {
			t.Fatalf("compact flight leaked %q", secret)
		}
	}
	var got struct {
		Accounts  []flightAccountView  `json:"accounts"`
		Tokens    []flightTokenView    `json:"tokens"`
		Models    []reqlog.ModelFlight `json:"models"`
		Recent    []map[string]any     `json:"recent"`
		Inference reqlog.Inference     `json:"inference"`
		Healthy   int                  `json:"healthy"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Healthy != 1 || len(got.Accounts) != 1 || len(got.Tokens) != 1 || len(got.Models) != 1 || len(got.Recent) != 1 {
		t.Fatalf("unexpected compact flight shape: %+v", got)
	}
	a := got.Accounts[0]
	if a.UID != "u1" || a.Nickname != "nick" || a.InFlight != 1 || a.InFlightPeak != 1 || a.InFlightLimit != 2 {
		t.Fatalf("account view: %+v", a)
	}
	tv := got.Tokens[0]
	if tv.ID != tok.ID || tv.Name != "child" || tv.InFlight != 1 || tv.InFlightPeak != 1 || tv.MaxConcurrency != 0 {
		t.Fatalf("token view: %+v", tv)
	}
	if got.Inference.Peak != 1 || got.Inference.Current != 0 || got.Inference.Generating != 0 {
		t.Fatalf("inference counters: %+v", got.Inference)
	}
	if got.Models[0].Model != "cn:test" || got.Models[0].Peak != 1 || got.Models[0].Current != 0 {
		t.Fatalf("model counters: %+v", got.Models[0])
	}
	row := got.Recent[0]
	timing, _ := row["timing"].(map[string]any)
	if row["prompt_tokens"] != float64(310000) || row["ttfb_ms"] != float64(300) || timing["gateway_ms"] != float64(15) || timing["generation_ms"] != float64(300) {
		t.Fatalf("recent row: %+v", row)
	}
	if _, leaked := row["client_ip"]; leaked {
		t.Fatal("recent row must omit client IP")
	}
}

func TestFlightEmptyComponents(t *testing.T) {
	pn := New(Config{Version: "test", APIKey: "admin"})
	req := httptest.NewRequest("GET", "/panel/api/flight", nil)
	req.Header.Set("Authorization", "Bearer admin")
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d", rec.Code)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"accounts", "tokens", "models", "recent"} {
		if string(got[key]) != "[]" {
			t.Fatalf("empty %s=%s want []", key, got[key])
		}
	}
}
