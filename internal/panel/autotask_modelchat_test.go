package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// modelChatFake：/v2/chat/completions 按 failChat 成功 SSE 或 500；/v2/report 按 failReport。
func modelChatFake(t *testing.T, failChat, failReport bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v2/chat/completions"):
			if failChat {
				http.Error(w, `{"code":1,"msg":"boom"}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"2\"}}]}\n\ndata: [DONE]\n\n"))
		case strings.HasSuffix(r.URL.Path, "/v2/report"):
			if failReport {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunModelChat(t *testing.T) {
	old := reportGap
	reportGap = 0
	t.Cleanup(func() { reportGap = old })

	// 成功：accept（忽略错误）→ 真实对话 → 上报 → 完成
	p, a := newAutoRunPanel(t, modelChatFake(t, false, false))
	if msg, err := runModelChat(p, a); err != nil || msg != "已完成 glm-5.2 对话并上报" {
		t.Errorf("runModelChat=%q err=%v", msg, err)
	}

	// 对话失败（HTTP 500）→ 报错
	p, a = newAutoRunPanel(t, modelChatFake(t, true, false))
	if _, err := runModelChat(p, a); err == nil || !strings.Contains(err.Error(), "对话") {
		t.Errorf("对话失败应报错: %v", err)
	}

	// 上报失败 → 返回提示消息（err=nil）
	p, a = newAutoRunPanel(t, modelChatFake(t, false, true))
	if msg, err := runModelChat(p, a); err != nil || !strings.Contains(msg, "进度上报失败") {
		t.Errorf("上报失败: %q %v", msg, err)
	}
	_ = time.Second
}
