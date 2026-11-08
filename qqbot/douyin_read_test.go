package qqbot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// douyin_read_test.go —— 读抖音（走本机 ego 浏览器服务）。
//
// 服务接口：POST /read {"url":...} → {"ok":true,"title":...,"core":...,"comments":[...]}

// fakeReader 起一个假读取服务。
func fakeReader(t *testing.T, body string, status int, wantToken string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wantToken != "" && r.Header.Get("Authorization") != "Bearer "+wantToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false,"error":"unauthorized"}`)
			return
		}
		if status != 0 && status != http.StatusOK {
			w.WriteHeader(status)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
}

// 未配置服务 → 工具直接报错（不是静默返回空）。
func TestTool_douyin_readNotConfigured(t *testing.T) {
	b := newToolTestBridge(t) // DouyinReaderURL 默认空
	_, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2},
		"douyin_read", map[string]any{"url": "https://v.douyin.com/x/"})
	if err == nil {
		t.Error("未配置读取服务时应返回 error")
	}
	if !strings.Contains(err.Error(), "未启用") {
		t.Errorf("错误信息应说明未启用，实际 %v", err)
	}
}

// 正常读取：解析 + 渲染成模型可读文本。
func TestTool_douyin_readOK(t *testing.T) {
	body := `{"ok":true,"videoId":"7705","title":"哈哈哈哈哈 #AI猫咪表情复刻",
		"publishTime":"2026-11-06 19:47","stats":["3.5万","1492","3955","9.3万"],
		"aiGenerated":true,"core":"正文内容\n— 评论 —\n评论一","elapsed":8.2}`
	srv := fakeReader(t, body, 0, "secret")
	defer srv.Close()

	b := newToolTestBridgeWith(t, func(c *Config) {
		c.DouyinReaderURL = srv.URL
		c.DouyinReaderToken = "secret"
	})
	got, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2},
		"douyin_read", map[string]any{"url": "https://v.douyin.com/0s26FT1pOjc/"})
	if err != nil {
		t.Fatalf("工具执行失败: %v", err)
	}
	for _, want := range []string{"哈哈哈哈哈", "2026-11-06 19:47", "点赞 3.5万", "AI 生成", "正文内容"} {
		if !strings.Contains(got, want) {
			t.Errorf("输出应含 %q，实际：\n%s", want, got)
		}
	}
}

// token 不对 → 明确报鉴权失败，而不是含糊的"解析失败"。
func TestTool_douyin_readBadToken(t *testing.T) {
	srv := fakeReader(t, `{"ok":false}`, 0, "correct-token")
	defer srv.Close()

	b := newToolTestBridgeWith(t, func(c *Config) {
		c.DouyinReaderURL = srv.URL
		c.DouyinReaderToken = "wrong-token"
	})
	_, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2},
		"douyin_read", map[string]any{"url": "https://v.douyin.com/x/"})
	if err == nil {
		t.Fatal("token 不对应返回 error")
	}
	if !strings.Contains(err.Error(), "鉴权") {
		t.Errorf("错误信息应提到鉴权，实际 %v", err)
	}
}

// 服务返回 ok=false（风控/内容为空）→ 工具报错，不编内容。
func TestTool_douyin_readServiceError(t *testing.T) {
	srv := fakeReader(t, `{"ok":false,"error":"BLOCKED=CAPTCHA"}`, 0, "t")
	defer srv.Close()

	b := newToolTestBridgeWith(t, func(c *Config) {
		c.DouyinReaderURL = srv.URL
		c.DouyinReaderToken = "t"
	})
	_, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2},
		"douyin_read", map[string]any{"url": "https://v.douyin.com/x/"})
	if err == nil {
		t.Fatal("服务报错时工具应返回 error")
	}
	if !strings.Contains(err.Error(), "CAPTCHA") {
		t.Errorf("应把服务端错误透出来，实际 %v", err)
	}
}

// 缺 url 参数 → 明确报错。
func TestTool_douyin_readNoURL(t *testing.T) {
	b := newToolTestBridgeWith(t, func(c *Config) {
		c.DouyinReaderURL = "http://127.0.0.1:1"
		c.DouyinReaderToken = "t"
	})
	if _, err := callTool(t, b, &Event{MessageType: "private", UserID: 1, SelfID: 2},
		"douyin_read", map[string]any{}); err == nil {
		t.Error("缺 url 应返回 error")
	}
}
