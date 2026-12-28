package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panel"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/safego"
	"github.com/linguo2625469/workbuddy2api-panel/internal/tokenstore"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const flightAdmin = "fixture-admin"

func flightFixture(t *testing.T, transport roundTripFunc) (*Handler, tokenstore.Token) {
	t.Helper()
	p := testPoolWith(&auth.Auth{UID: "a", AccessToken: "fixture", ExpiresAt: 9999999999})
	p.SetMaxInFlight(4)
	keys, err := tokenstore.Open("")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := keys.Create("fixture", 0, time.Time{}, nil, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	log := reqlog.New(reqlog.Config{})
	t.Cleanup(func() { log.Close(); _ = keys.Close() })
	pn := panel.New(panel.Config{Pool: p, Tokens: keys, APIKey: flightAdmin, RequestLog: log})
	up := &upstream.Client{HTTP: &http.Client{Transport: transport}, ChatBaseCN: "https://fake.example"}
	return NewHandler(Config{Pool: p, Upstream: up, RequestLog: log, Tokens: keys, APIKey: flightAdmin, Panel: pn}), tok
}

func flightRequest(ctx context.Context, path, key string, stream bool) *http.Request {
	body := map[string]any{"model": "cn:test", "stream": stream, "max_tokens": 16}
	if path == "/v1/responses" {
		body["input"] = "hi"
	} else {
		body["messages"] = []map[string]string{{"role": "user", "content": "hi"}}
	}
	raw, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(ctx, "POST", path, strings.NewReader(string(raw)))
	if path == "/v1/messages" {
		r.Header.Set("x-api-key", key)
	} else {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return r
}

func TestFlightParallelProtocols(t *testing.T) {
	// 让每个请求到达上游后停住。只有所有请求能并行进入，才会放行响应。
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	h, tok := flightFixture(t, func(r *http.Request) (*http.Response, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sseOK))}, nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	var wg sync.WaitGroup
	defer func() { unblock(); wg.Wait() }()
	paths := []string{"/v1/chat/completions", "/v1/chat/completions", "/v1/messages", "/v1/responses"}
	for i, path := range paths {
		key := tok.Key
		if i == 0 {
			key = flightAdmin
		}
		r := flightRequest(ctx, path, key, i%2 == 1)
		wg.Add(1)
		safego.Go("test parallel inference", func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Body.Len() == 0 {
				t.Errorf("%s: HTTP %d, length=%d", path, w.Code, w.Body.Len())
			}
		})
	}
	for range paths {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("requests did not reach upstream concurrently")
		}
	}
	get := func(path string, target any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+flightAdmin)
		h.ServeHTTP(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), tok.Key) || strings.Contains(w.Body.String(), flightAdmin) {
			t.Fatalf("%s: HTTP %d or credential in response", path, w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), target); err != nil {
			t.Fatal(err)
		}
	}
	check := func(total, child, admin int64) {
		t.Helper()
		var m reqlog.Snapshot
		get("/panel/api/request_metrics", &m)
		if m.Inference.Current != total || m.Inference.Peak != 4 || m.Inference.Waiting != total || m.Inference.Generating != 0 {
			t.Fatalf("phase totals: %+v", m.Inference)
		}
		if m.InFlight != total || m.InFlightPeak != 4 || len(m.Models) != 1 || m.Models[0].Model != "cn:test" || m.Models[0].Current != total || m.Models[0].Peak != 4 || m.GlobalKey.Current != admin || m.GlobalKey.Peak != 1 {
			t.Fatalf("unexpected metrics: %+v", m)
		}
		var k struct {
			Tokens []reqlog.Flight `json:"tokens"`
		}
		get("/panel/api/tokens", &k)
		if len(k.Tokens) != 1 || k.Tokens[0].Current != child || k.Tokens[0].Peak != 3 {
			t.Fatalf("unlimited token: %+v", k)
		}
		var a struct {
			Accounts []reqlog.Flight `json:"accounts"`
		}
		get("/panel/api/overview", &a)
		if len(a.Accounts) != 1 || a.Accounts[0].Current != total || a.Accounts[0].Peak != 4 {
			t.Fatalf("account: %+v", a)
		}
	}
	check(4, 3, 1)
	unblock()
	wg.Wait()
	check(0, 0, 0)
	s := h.cfg.RequestLog.Snapshot()
	if s.Completed != 4 || s.Succeeded != 4 || len(s.Recent) != 4 {
		t.Fatalf("expected 4 successful logical requests, got %+v", s)
	}
	counts := map[string]int{}
	for _, e := range s.Recent {
		counts[e.Path]++
		if e.Attempts != 1 || e.Timing == nil || e.Timing.GenerationMs == nil || e.Timing.SlotWaitMs != 0 || e.Timing.HeadersMs > e.Timing.UpstreamMs || e.Timing.UpstreamMs+e.Timing.GatewayMs != e.TTFBMs {
			t.Errorf("timing %s: %+v", e.Path, e.Timing)
		}
	}
	if counts[paths[0]] != 2 || counts[paths[2]] != 1 || counts[paths[3]] != 1 {
		t.Errorf("wrong entrypoint counts: %v", counts)
	}
	t.Log("all four requests held: account=4, model=4, unlimited token=3, global key=1; all released")
}

func TestFlightPoolBusyVsTokenLimit(t *testing.T) {
	withShortStickyWait(t, 45*time.Millisecond)
	h, tok := flightFixture(t, func(*http.Request) (*http.Response, error) { t.Fatal("overloaded request dispatched"); return nil, nil })
	p := h.cfg.Pool
	p.SetMaxInFlight(1)
	if !p.Acquire("a") {
		t.Fatal("pre-acquire failed")
	}
	defer p.Release("a")
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, flightRequest(context.Background(), path, tok.Key, true))
		e := h.cfg.RequestLog.Snapshot().Recent[0]
		if w.Code != 429 || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "pool_busy") || e.ErrorCode != "pool_busy" || e.Attempts != 0 || e.Timing == nil || e.Timing.SlotWaitMs < 40 || e.Timing.GenerationMs != nil || e.Timing.UpstreamMs != 0 {
			t.Fatalf("%s busy: HTTP %d event=%+v timing=%+v", path, w.Code, e, e.Timing)
		}
	}
	h.cfg.Tokens.SetLimits(tok.ID, 0, 1)
	release, err := h.cfg.Tokens.Acquire(tok.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, flightRequest(context.Background(), "/v1/messages", tok.Key, false))
	e := h.cfg.RequestLog.Snapshot().Recent[0]
	if w.Code != 429 || e.ErrorCode != "token_concurrency_limited" || e.Attempts != 0 || e.Timing != nil {
		t.Fatalf("token rejection: %+v", e)
	}
}

func TestFlightTimeoutAndCancellationRelease(t *testing.T) {
	for _, mode := range []string{"timeout", "canceled", "stream_timeout"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h, tok := flightFixture(t, func(r *http.Request) (*http.Response, error) {
				switch mode {
				case "canceled":
					cancel()
					return nil, r.Context().Err()
				case "stream_timeout":
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(flightTimeoutReader{})}, nil
				default:
					return nil, timeoutErr{true}
				}
			})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, flightRequest(ctx, "/v1/chat/completions", tok.Key, mode == "stream_timeout"))
			s := h.cfg.RequestLog.Snapshot()
			e := s.Recent[0]
			a, _ := h.cfg.Pool.Status("a")
			want := map[string]string{"timeout": "upstream_timeout", "canceled": "client_canceled", "stream_timeout": "upstream_stream_timeout"}[mode]
			if e.ErrorCode != want || e.OK || e.Attempts != 1 || e.Timing == nil || e.Timing.GenerationMs != nil || a.InFlight != 0 || a.ConsecutiveFails != 0 || a.SuccessCount != 0 || a.Cooling || s.InFlight != 0 || s.Models[0].Current != 0 || h.cfg.Tokens.InFlight(tok.ID) != 0 {
				t.Fatalf("%s: HTTP=%d event=%+v current=%d", mode, w.Code, e, a.InFlight)
			}
			if mode == "timeout" && (w.Code != 503 || strings.Contains(w.Body.String(), "no healthy account")) {
				t.Fatalf("wrong timeout response %s", w.Body)
			}
			if mode == "stream_timeout" && (w.Code != 502 || !strings.Contains(w.Body.String(), want)) {
				t.Fatalf("stream timeout before first frame: HTTP %d", w.Code)
			}
		})
	}
}

type flightTimeoutReader struct{}

func (flightTimeoutReader) Read([]byte) (int, error) { return 0, timeoutErr{true} }

// 读完首帧再触发超时，验证实时生成中、已开流错误以及三个适配器的收尾。
type flightReadFunc func([]byte) (int, error)

func (f flightReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestFlightTimeoutAfterFirstFrame(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
		t.Run(path, func(t *testing.T) {
			var log *reqlog.Recorder
			middle := false
			h, tok := flightFixture(t, func(r *http.Request) (*http.Response, error) {
				chunk := strings.SplitN(sseOK, "\n\n", 2)[0] + "\n\n"
				body := io.MultiReader(strings.NewReader(chunk), flightReadFunc(func([]byte) (int, error) {
					s := log.Snapshot().Inference
					middle = s.Current == 1 && s.Waiting == 0 && s.Generating == 1
					return 0, timeoutErr{true}
				}))
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(body)}, nil
			})
			log = h.cfg.RequestLog
			w := httptest.NewRecorder()
			h.ServeHTTP(w, flightRequest(context.Background(), path, tok.Key, true))
			s := log.Snapshot()
			e := s.Recent[0]
			if !middle || w.Code != 200 || !strings.Contains(w.Body.String(), "error") || e.Outcome != reqlog.OutcomeStreamError || e.ErrorCode != "upstream_stream_timeout" || e.Timing == nil || e.Timing.GenerationMs == nil || s.Inference.Current != 0 || s.Inference.Generating != 0 {
				t.Fatalf("middle=%t status=%d event=%+v result=%s", middle, w.Code, e, w.Body)
			}
		})
	}
}

func TestFlightAdmissionAndAdminScope(t *testing.T) {
	h, tok := flightFixture(t, func(*http.Request) (*http.Response, error) { t.Fatal("no inference expected"); return nil, nil })
	for _, path := range []string{"/panel/api/request_metrics", "/panel/api/tokens", "/panel/api/overview"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+tok.Key)
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s accessible to child token: HTTP %d", path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, flightRequest(context.Background(), "/v1/messages/count_tokens", tok.Key, false))
	if w.Code != 200 || h.cfg.RequestLog.Snapshot().Completed != 0 {
		t.Fatalf("count_tokens: HTTP %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, flightRequest(context.Background(), "/v1/responses", "invalid", false))
	s := h.cfg.RequestLog.Snapshot()
	if w.Code != 401 || s.Inference.Peak != 0 || s.Completed != 1 || len(s.Models) != 0 || s.InFlight != 0 || s.Recent[0].ErrorCode != "invalid_api_key" {
		t.Fatal("unauthorized requests must not inflate inference peak")
	}
}

func TestFlightSlotBudgetShared(t *testing.T) {
	if stickyWaitBudget != 500*time.Millisecond {
		t.Fatalf("production wait budget %s", stickyWaitBudget)
	}
	h, tok := flightFixture(t, func(*http.Request) (*http.Response, error) { t.Fatal("busy request reached upstream"); return nil, nil })
	p := h.cfg.Pool
	p.SetMaxInFlight(1)
	if !p.Acquire("a") {
		t.Fatal("pre-acquire")
	}
	defer p.Release("a")
	var b slotBudget
	ctx := context.Background()
	if a, reason := b.sticky(ctx, p, "a", "test"); a != nil || reason == "" {
		t.Fatal("expected sticky busy")
	}
	used := b.waited
	if a, _, busy := b.take(ctx, p, nil, "test", []string{"cn", "global"}); a != nil || !busy || b.waited != used || used < stickyWaitBudget {
		t.Fatalf("expected one shared budget, sticky=%v total=%v", used, b.waited)
	}
	t.Logf("shared wait: sticky=%v total=%v", used, b.waited)
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(30*time.Millisecond, cancel)
	defer timer.Stop()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, flightRequest(cancelCtx, "/v1/chat/completions", tok.Key, false))
	s := h.cfg.RequestLog.Snapshot()
	e := s.Recent[0]
	a, _ := p.Status("a")
	if e.ErrorCode != "client_canceled" || e.Attempts != 0 || e.Outcome != reqlog.OutcomeInterrupted || a.InFlight != 1 || s.Inference.Current != 0 || h.cfg.Tokens.InFlight(tok.ID) != 0 {
		t.Fatalf("canceled wait: %+v", e)
	}
}

func TestFlightTimingAcrossRetry(t *testing.T) {
	start := time.Now()
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	st := newChatStat(start, "cn:test", true)
	st.slots.waited = 20 * time.Millisecond
	st.observeHop(upstream.ChatTiming{Sent: at(25), Returned: at(65)}, time.Time{}, at(75))
	st.observeHop(upstream.ChatTiming{Sent: at(180), Returned: at(200)}, at(220), at(310))
	parts := st.timing(at(315))
	if parts.SlotWaitMs != 20 || parts.HeadersMs != 60 || parts.UpstreamMs != 90 || parts.GatewayMs != 130 || st.ttfb != 220*time.Millisecond || parts.GenerationMs == nil || *parts.GenerationMs != 90 {
		t.Fatalf("unexpected retry breakdown %+v", parts)
	}
}
