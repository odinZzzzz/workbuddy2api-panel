package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// commonHeaders：设备授权请求的固定头（Origin/Referer 必须成对且同源）。
func TestCommonHeaders(t *testing.T) {
	req := httptest.NewRequest("POST", "https://example.com/x", nil)
	commonHeaders(req, "https://origin.test")

	want := map[string]string{
		"Content-Type":     "application/json",
		"X-Requested-With": "XMLHttpRequest",
		"Origin":           "https://origin.test",
		"Referer":          "https://origin.test/",
	}
	for k, v := range want {
		if got := req.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if req.Header.Get("Accept") == "" {
		t.Error("Accept 不应为空")
	}
	if req.Header.Get("User-Agent") == "" {
		t.Error("User-Agent 不应为空")
	}
}

func TestJoinMsg(t *testing.T) {
	if got := joinMsg("a", "b", "c"); got != "a；b；c" {
		t.Errorf("joinMsg = %q, want %q", got, "a；b；c")
	}
	if got := joinMsg("a", "", "c"); got != "a；c" {
		t.Errorf("空段应跳过，得到 %q", got)
	}
	if got := joinMsg(); got != "" {
		t.Errorf("无参应返回空串，得到 %q", got)
	}
}

// doJSON：成功解信封、HTTP 错误、解析失败、业务 code 非 0 四种路径。
func TestDoJSON(t *testing.T) {
	old := loginHTTP
	defer func() { loginHTTP = old }()

	cases := []struct {
		name     string
		status   int
		body     string
		wantErr  string // 空 = 期望成功
		wantCode int
	}{
		{"成功", 200, `{"code":0,"msg":"ok","data":{"k":1}}`, "", 200},
		{"HTTP 错误", 500, ``, "http_error", 500},
		{"解析失败", 200, `not-json`, "parse failed", 200},
		{"业务错误", 200, `{"code":1001,"msg":"bad"}`, "code=1001", 200},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 固定头必须由 doJSON 注入
			if r.Header.Get("Origin") == "" {
				t.Errorf("%s: 缺少 Origin 头", c.name)
			}
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		loginHTTP = srv.Client()

		data, code, err := doJSON("POST", srv.URL, "bearer-x", strings.NewReader(`{}`), "https://origin.test")
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("%s: 意外错误 %v", c.name, err)
			}
			if string(data) != `{"k":1}` {
				t.Errorf("%s: data = %s", c.name, data)
			}
		} else {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err = %v, want 含 %q", c.name, err, c.wantErr)
			}
		}
		if code != c.wantCode {
			t.Errorf("%s: code = %d, want %d", c.name, code, c.wantCode)
		}
		srv.Close()
	}
}

// doJSON：URL 非法时在建请求阶段就失败。
func TestDoJSONBadURL(t *testing.T) {
	if _, _, err := doJSON("GET", "://bad", "", nil, "https://o"); err == nil {
		t.Error("非法 URL 应返回错误")
	}
}
