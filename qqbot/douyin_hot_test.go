package qqbot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// douyin_hot_test.go —— 抖音热榜（免登接口）。
//
// 接口实测：https://www.iesdouyin.com/web/api/v2/hotsearch/billboard/word/
// 返回 {"word_list":[{"word":"成都蓉城致歉","hot_value":11904903,"label":3}, ...]}

// fakeHotServer 起一个假热榜接口。
func fakeHotServer(t *testing.T, body string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 && status != http.StatusOK {
			w.WriteHeader(status)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
}

// 正常解析：按顺序返回，热度保留原值。
func TestFetchDouyinHot(t *testing.T) {
	resetDouyinHotCache()
	srv := fakeHotServer(t, `{"status_code":0,"word_list":[
		{"word":"成都蓉城致歉","hot_value":11904903,"label":3},
		{"word":"三角洲新赛季","hot_value":5230000,"label":1}
	]}`, 0)
	defer srv.Close()
	old := douyinHotURL
	douyinHotURL = srv.URL
	defer func() { douyinHotURL = old; resetDouyinHotCache() }()

	items, err := fetchDouyinHot(false)
	if err != nil {
		t.Fatalf("不该失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("应解析出 2 条，实际 %d", len(items))
	}
	if items[0].Word != "成都蓉城致歉" || items[0].HotValue != 11904903 {
		t.Errorf("首条不对: %+v", items[0])
	}
}

// 空 data → 返回 error（不许编）。
func TestFetchDouyinHotEmpty(t *testing.T) {
	resetDouyinHotCache()
	srv := fakeHotServer(t, `{"status_code":0,"word_list":[]}`, 0)
	defer srv.Close()
	old := douyinHotURL
	douyinHotURL = srv.URL
	defer func() { douyinHotURL = old; resetDouyinHotCache() }()

	if _, err := fetchDouyinHot(false); err == nil {
		t.Error("空榜单应返回 error（宁可报错也不许编）")
	}
}

// 坏 JSON → error 而不是 panic。
func TestFetchDouyinHotBadJSON(t *testing.T) {
	resetDouyinHotCache()
	srv := fakeHotServer(t, `not json at all`, 0)
	defer srv.Close()
	old := douyinHotURL
	douyinHotURL = srv.URL
	defer func() { douyinHotURL = old; resetDouyinHotCache() }()

	if _, err := fetchDouyinHot(false); err == nil {
		t.Error("坏 JSON 应返回 error")
	}
}

// 缓存生效：10 分钟内第二次不再打接口。
func TestFetchDouyinHotCaches(t *testing.T) {
	resetDouyinHotCache()
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = io.WriteString(w, `{"word_list":[{"word":"A","hot_value":1}]}`)
	}))
	defer srv.Close()
	old := douyinHotURL
	douyinHotURL = srv.URL
	defer func() { douyinHotURL = old; resetDouyinHotCache() }()

	if _, err := fetchDouyinHot(false); err != nil {
		t.Fatal(err)
	}
	if _, err := fetchDouyinHot(false); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Errorf("10 分钟内应只请求 1 次（缓存），实际 %d 次", hits)
	}

	// force=true 要穿透缓存
	if _, err := fetchDouyinHot(true); err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Errorf("force=true 应再请求一次，实际共 %d 次", hits)
	}
}

// 热度格式化：万/亿/原值三个档位。
func TestFormatHotValue(t *testing.T) {
	cases := map[int64]string{
		0:         "0",
		9999:      "9999",
		10000:     "1.0万",
		11904903:  "1190.5万",
		100000000: "1.0亿",
	}
	for in, want := range cases {
		if got := formatHotValue(in); got != want {
			t.Errorf("formatHotValue(%d) = %q, want %q", in, got, want)
		}
	}
}

// 渲染：limit 边界（默认 10 / 上限 20 / 超过实际条数）。
func TestRenderDouyinHot(t *testing.T) {
	items := make([]douyinHotItem, 25)
	for i := range items {
		items[i] = douyinHotItem{Word: "词", HotValue: int64(i + 1)}
	}
	cases := []struct {
		limit int
		wantN int // 期望行数（不含标题）
	}{
		{0, 10},   // 默认 10
		{5, 5},    // 指定 5
		{20, 20},  // 上限 20
		{100, 20}, // 超上限按 20
	}
	for _, c := range cases {
		out := renderDouyinHot(items, c.limit)
		lines := strings.Split(out, "\n")
		got := len(lines) - 1 // 去掉标题行
		if got != c.wantN {
			t.Errorf("limit=%d 应输出 %d 行，实际 %d", c.limit, c.wantN, got)
		}
		if !strings.HasPrefix(lines[0], "抖音热榜") {
			t.Errorf("首行应是标题，实际 %q", lines[0])
		}
	}

	// 实际条数少于 limit 时不越界
	short := renderDouyinHot(items[:3], 10)
	if n := len(strings.Split(short, "\n")) - 1; n != 3 {
		t.Errorf("只有 3 条时应输出 3 行，实际 %d", n)
	}
}

// 工具端到端：走注册表执行，返回渲染后的列表。
func TestTool_douyin_hot(t *testing.T) {
	resetDouyinHotCache()
	srv := fakeHotServer(t, `{"word_list":[
		{"word":"成都蓉城致歉","hot_value":11904903},
		{"word":"测试热搜","hot_value":52300}
	]}`, 0)
	defer srv.Close()
	old := douyinHotURL
	douyinHotURL = srv.URL
	defer func() { douyinHotURL = old; resetDouyinHotCache() }()

	b := newToolTestBridge(t)
	got, err := callTool(t, b, &Event{MessageType: "group", GroupID: 100, UserID: 1, SelfID: 2},
		"douyin_hot", map[string]any{"limit": 2})
	if err != nil {
		t.Fatalf("工具执行失败: %v", err)
	}
	if !strings.Contains(got, "成都蓉城致歉") {
		t.Errorf("应含首条热榜，实际 %s", got)
	}
	if !strings.Contains(got, "1190.5万") {
		t.Errorf("热度应格式化为万，实际 %s", got)
	}
}

// 接口不可达时工具返回 error（不许编内容）。
func TestTool_douyin_hotBackendDown(t *testing.T) {
	resetDouyinHotCache()
	old := douyinHotURL
	douyinHotURL = "http://127.0.0.1:1/never"
	defer func() { douyinHotURL = old; resetDouyinHotCache() }()

	b := newToolTestBridge(t)
	if _, err := callTool(t, b, &Event{MessageType: "group", GroupID: 100, UserID: 1, SelfID: 2},
		"douyin_hot", nil); err == nil {
		t.Error("接口不可达应返回 error")
	}
	_ = time.Now
}
