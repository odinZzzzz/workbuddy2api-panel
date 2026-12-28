package httpauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func reqWithHeaders(h map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return r
}

func TestVerifyAPIKey(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		headers map[string]string
		want    bool
	}{
		{"空 key 放行", "", nil, true},
		{"空 key 放行任意头", "", map[string]string{"Authorization": "Bearer x"}, true},
		{"Bearer 正确", "sk-abc123", map[string]string{"Authorization": "Bearer sk-abc123"}, true},
		{"x-api-key 正确", "sk-abc123", map[string]string{"x-api-key": "sk-abc123"}, true},
		{"两把都对", "sk-abc123", map[string]string{"Authorization": "Bearer sk-abc123", "x-api-key": "sk-abc123"}, true},
		{"Bearer 错但 x-api-key 对", "sk-abc123", map[string]string{"Authorization": "Bearer wrong", "x-api-key": "sk-abc123"}, true},
		{"Bearer 对但 x-api-key 错", "sk-abc123", map[string]string{"Authorization": "Bearer sk-abc123", "x-api-key": "wrong"}, true},
		{"两个都错", "sk-abc123", map[string]string{"Authorization": "Bearer wrong", "x-api-key": "wrong"}, false},
		{"缺头", "sk-abc123", nil, false},
		{"x-api-key 大小写敏感", "sk-abc123", map[string]string{"x-api-key": "SK-ABC123"}, false},
		{"x-api-key 多余空格", "sk-abc123", map[string]string{"x-api-key": " sk-abc123"}, false},
		{"Bearer 前缀大小写不符且无 x-api-key", "sk-abc123", map[string]string{"Authorization": "bearer sk-abc123"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := VerifyAPIKey(reqWithHeaders(c.headers), c.key); got != c.want {
				t.Errorf("VerifyAPIKey(key=%q, headers=%v) = %v, want %v", c.key, c.headers, got, c.want)
			}
		})
	}
}

func TestPresentedKey(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"Bearer 优先", map[string]string{"Authorization": "Bearer sk-bearer", "x-api-key": "sk-x"}, "sk-bearer"},
		{"只有 x-api-key", map[string]string{"x-api-key": "sk-x"}, "sk-x"},
		{"只有 Bearer", map[string]string{"Authorization": "Bearer sk-bearer"}, "sk-bearer"},
		{"都没有", nil, ""},
		{"非 Bearer 方案回退 x-api-key", map[string]string{"Authorization": "Basic abc", "x-api-key": "sk-x"}, "sk-x"},
		{"Bearer 空 token", map[string]string{"Authorization": "Bearer "}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := PresentedKey(reqWithHeaders(c.headers)); got != c.want {
				t.Errorf("PresentedKey(headers=%v) = %q, want %q", c.headers, got, c.want)
			}
		})
	}
}
