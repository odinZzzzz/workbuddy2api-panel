package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

const revokedAuthHeader = `Bearer realm="copilot", error="invalid_token", error_description="Session has been revoked, please login again"`

func TestHeaderSessionRevoked(t *testing.T) {
	h := http.Header{}
	h.Set("WWW-Authenticate", revokedAuthHeader)
	if !HeaderSessionRevoked(h) {
		t.Fatal("应识别 WWW-Authenticate 中的 Session has been revoked")
	}
	if HeaderSessionRevoked(http.Header{}) {
		t.Fatal("空响应头不应命中")
	}
	h2 := http.Header{}
	h2.Set("WWW-Authenticate", `Bearer realm="copilot", error="invalid_token"`)
	if HeaderSessionRevoked(h2) {
		t.Fatal("仅 invalid_token 不足以判定撤销（普通 401 不误杀）")
	}
}

func TestClassifySessionRevokedBody(t *testing.T) {
	if k := Classify(401, `{"error":"Session has been revoked, please login again"}`); k != ErrSessionRevoked {
		t.Fatalf("正文明确撤销应归 ErrSessionRevoked，得到 %v", k)
	}
	// 既有 12153 语义不变
	if k := Classify(401, `{"code":12153,"msg":"Offline user session not found"}`); k != ErrSessionDead {
		t.Fatalf("12153 仍归 ErrSessionDead，得到 %v", k)
	}
}

func TestClassifyModelOffline(t *testing.T) {
	body := `{"code":11166,"msg":"model [gemini-4-hydrogen] is offline since 10:00"}`
	if !IsModelOffline(503, body) {
		t.Fatal("11166 / model is offline 应命中 IsModelOffline")
	}
	if k := Classify(503, body); k != ErrModelOffline {
		t.Fatalf("Classify 应归 ErrModelOffline，得到 %v", k)
	}
	if IsModelOffline(200, `{"code":0,"msg":"ok"}`) {
		t.Fatal("正常响应不应命中")
	}
	if StringsKind := Classify(503, `{"code":11166,"msg":"model [x] is offline"}`); StringsKind != ErrModelOffline {
		t.Fatalf("got %v", StringsKind)
	}
}

// ChatStreamContext 必须在 401 HTML 正文没有关键词时，靠 WWW-Authenticate 头识别撤销。
func TestChatStreamContextDetectsRevokedHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", revokedAuthHeader)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "<html><head><title>401 Authorization Required</title></head></html>")
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, GlobalEnabled: true}
	a := &auth.Auth{AccessToken: "tok"}
	_, _, _, err := c.ChatStreamContext(context.Background(), a, []byte(`{"model":"x","messages":[]}`), "", ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != ErrSessionRevoked {
		t.Fatalf("want ErrSessionRevoked from header, got %v", err)
	}
}
