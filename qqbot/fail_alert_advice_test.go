package qqbot

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestAlertAdviceTiers(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"auth", &gatewayHTTPError{Status: 401, Code: "unauthorized"}, "重新登录"},
		{"rate", &gatewayHTTPError{Status: 429, Code: "rate_limited"}, "限流"},
		{"down", &gatewayHTTPError{Status: 503, Code: "no_healthy_account"}, "账号池"},
		{"image", &gatewayHTTPError{Status: 400, Code: "image_invalid"}, "图片"},
		{"badreq", &gatewayHTTPError{Status: 400, Code: "bad_request"}, "chat_error_body"},
		{"timeout", errors.New("gateway transport: context deadline exceeded"), "超时"},
		{"transport", errors.New("gateway transport: connection refused"), "连不上网关"},
		{"empty", errors.New("gateway empty_retry: 网关返回空 choices"), "降档"},
		{"none", nil, "没有正文"},
	}
	for _, c := range cases {
		got := alertAdvice(c.err)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: advice=%q 应包含 %q", c.name, got, c.want)
		}
	}
}

// 告警文案必须带处置建议，否则收到告警还得回头翻日志。
func TestFailAlertIncludesAdvice(t *testing.T) {
	cfg, sentFn := newReplyGuardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"no_healthy_account"}}`))
	})
	cfg.FailAlertUser = 941628696
	cfg.FailAlertCooldownSeconds = 0
	b := New(cfg)
	ev := &Event{MessageType: "private", UserID: 1001, SelfID: 3467208422}
	b.reply(ev, "private:1001", "路人", "在吗", "在吗", nil, "", nil)

	sent := waitSent(t, sentFn, 1, 3e9)
	if len(sent) != 1 {
		t.Fatalf("应发一条告警，实际 %d", len(sent))
	}
	if !strings.Contains(sent[0], "处置=") || !strings.Contains(sent[0], "账号池") {
		t.Fatalf("告警应包含处置建议，实际 %s", sent[0])
	}
}
