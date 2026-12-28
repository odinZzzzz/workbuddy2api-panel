package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 11103「Backend [maas] is not supported」：模型级不可用——
//   - 返回 400 model_unavailable（不是 503 no_healthy_account）；
//   - 不冷却/不禁用账号；
//   - 每个账号只各试一次，收敛后不再打上游；
//   - /v1/models 自动隐藏该模型（按域判断），其它模型不受影响。
func TestModelUnsupported11103IsModelLevelAndPruned(t *testing.T) {
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = nil
	dynamicModelsCache.fetched = time.Time{}
	dynamicModelsCache.lastFail = time.Time{}
	dynamicModelsCache.Unlock()

	var chatCalls int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			status, body := 200, `{"code":0,"data":{"models":[{"id":"good-model"},{"id":"hy-image-3.5"}]}}`
			if r.Method != http.MethodGet {
				atomic.AddInt32(&chatCalls, 1)
				status = 400
				body = `{"code":11103,"msg":"Backend [maas] is not supported","displayMsg":{"en":"Model configuration error. Please switch models"}}`
			}
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	p := testPoolWith(
		&auth.Auth{UID: "cn1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "cn2", AccessToken: "at2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up, SoftCooldown: time.Minute})

	chatReq := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
			strings.NewReader(`{"model":"cn:hy-image-3.5","messages":[{"role":"user","content":"hi"}]}`)))
		return rec
	}

	rec := chatReq()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "model_unavailable") {
		t.Fatalf("应 400 model_unavailable，得到 %d %s", rec.Code, rec.Body.String())
	}
	if n := atomic.LoadInt32(&chatCalls); n != 2 {
		t.Fatalf("两个账号各试一次后应收敛，实际调用上游 %d 次", n)
	}
	for _, uid := range []string{"cn1", "cn2"} {
		st, _ := p.Status(uid)
		if st.Cooling || st.Disabled {
			t.Fatalf("模型级不支持不应冷却/禁用账号 %s: %+v", uid, st)
		}
	}

	// 第二次：该域账号都已被模型冷却挡住 → 不再打上游，直接 400 model_unavailable
	rec2 := chatReq()
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), "model_unavailable") {
		t.Fatalf("第二次应 400 model_unavailable，得到 %d %s", rec2.Code, rec2.Body.String())
	}
	if n := atomic.LoadInt32(&chatCalls); n != 2 {
		t.Fatalf("模型阻塞后不该再打上游，实际累计 %d 次", n)
	}

	// 目录：不可用模型被隐藏，正常模型仍在
	mrec := httptest.NewRecorder()
	h.ServeHTTP(mrec, httptest.NewRequest("GET", "/v1/models", nil))
	if mrec.Code != 200 {
		t.Fatalf("/v1/models code=%d body=%s", mrec.Code, mrec.Body.String())
	}
	if strings.Contains(mrec.Body.String(), "hy-image-3.5") {
		t.Fatalf("模型级不可用的模型仍出现在 /v1/models: %s", mrec.Body.String())
	}
	if !strings.Contains(mrec.Body.String(), "cn:good-model") {
		t.Fatalf("正常模型不应被误删: %s", mrec.Body.String())
	}
}
