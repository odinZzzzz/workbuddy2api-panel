package qqbot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// dynamic_tools_test.go —— 锁住「动态工具桥 + 自进化工具组」的闭环。
// 这些用例全在本地 httptest 上跑，不碰真实手机。

func newFakeHost(t *testing.T, handler http.HandlerFunc) (*DynamicTools, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewDynamicTools(srv.URL), srv
}

func TestDynamicEnabled(t *testing.T) {
	if NewDynamicTools("").Enabled() {
		t.Error("空 baseURL 应为未启用")
	}
	if !NewDynamicTools("http://127.0.0.1:8091/").Enabled() {
		t.Error("有 baseURL 应为启用")
	}
	// 未启用时拉定义返回 (nil, nil)，不是 error（正常状态，不该报错）
	defs, err := NewDynamicTools("").FetchDynamicDefs()
	if err != nil || defs != nil {
		t.Errorf("未启用应返回 (nil,nil)，got (%v,%v)", defs, err)
	}
	if _, err := NewDynamicTools("").Invoke("plugin__x__y", nil); err == nil {
		t.Error("未启用时 Invoke 应返回明确错误")
	}
}

func TestFetchDynamicDefs(t *testing.T) {
	list := []map[string]any{
		{"name": "plugin__hello__greet", "description": "问候", "parameters": map[string]any{"type": "object"}},
		{"name": "not_plugin", "description": "该被过滤", "parameters": map[string]any{"type": "object"}},
		{"name": "plugin__no_params", "description": "无参数"},
	}
	d, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tools" {
			t.Errorf("路径应为 /tools，got %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	})
	defs, err := d.FetchDynamicDefs()
	if err != nil {
		t.Fatalf("FetchDynamicDefs: %v", err)
	}
	if len(defs) != 2 {
		t.Fatalf("应只留 2 个 plugin__ 工具，got %d", len(defs))
	}
	if defs[0].Type != "function" || defs[0].Function.Name != "plugin__hello__greet" {
		t.Errorf("第一个定义不对: %+v", defs[0])
	}
	// 没给 parameters 的要补成 object，不能是 nil（模型会拿到坏 schema）
	if defs[1].Function.Parameters == nil {
		t.Error("缺 parameters 时应补 object")
	}
}

func TestFetchDynamicDefsCap(t *testing.T) {
	list := make([]map[string]any, 30)
	for i := range list {
		list[i] = map[string]any{"name": "plugin__p__t", "description": "x", "parameters": map[string]any{"type": "object"}}
	}
	d, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(list)
	})
	defs, err := d.FetchDynamicDefs()
	if err != nil || len(defs) != 24 {
		t.Errorf("应截断到 24，got %d err=%v", len(defs), err)
	}
}

func TestFetchDynamicDefsFailureNoPanic(t *testing.T) {
	d, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	if _, err := d.FetchDynamicDefs(); err == nil {
		t.Error("HTTP 500 应返回 error")
	}
	// 超时（本地服务 1.5s 上限）：服务端睡 2s，不能 panic
	d2, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	})
	if _, err := d2.FetchDynamicDefs(); err == nil {
		t.Error("超时应返回 error")
	}
}

func TestInvoke(t *testing.T) {
	var gotName string
	var gotArgs map[string]any
	d, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/invoke" {
			t.Errorf("路径应为 /invoke，got %s", r.URL.Path)
		}
		var body struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotName = body.Name
		_ = json.Unmarshal(body.Arguments, &gotArgs)
		_, _ = w.Write([]byte(`{"ok":true,"result":"你好"}`))
	})
	res, err := d.Invoke("plugin__hello__greet", json.RawMessage(`{"who":"手机"}`))
	if err != nil || res != "你好" {
		t.Fatalf("Invoke = %q, %v", res, err)
	}
	if gotName != "plugin__hello__greet" || gotArgs["who"] != "手机" {
		t.Errorf("参数没透传: name=%q args=%v", gotName, gotArgs)
	}
	// 空参数要补 {}
	if _, err := d.Invoke("plugin__hello__greet", nil); err != nil {
		t.Errorf("空参数不该报错: %v", err)
	}
}

func TestInvokeHostError(t *testing.T) {
	d, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"插件炸了"}`))
	})
	_, err := d.Invoke("plugin__x__y", json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "插件炸了") {
		t.Errorf("ok:false 应转成 error，got %v", err)
	}
}

func TestValidPluginName(t *testing.T) {
	ok := []string{"hello", "my_plugin", "gen123", "a-b_c"}
	for _, n := range ok {
		if err := validPluginName(n); err != nil {
			t.Errorf("合法名 %q 被拒: %v", n, err)
		}
	}
	bad := []string{"", "../evil", "/abs", "a/b", "a\\b", "a..b", strings.Repeat("x", 41), "含中文"}
	for _, n := range bad {
		if err := validPluginName(n); err == nil {
			t.Errorf("非法名 %q 应被拒", n)
		}
	}
}

func TestSelfEvolveToolsShape(t *testing.T) {
	specs := SelfEvolveTools(NewDynamicTools("http://127.0.0.1:8091"))
	if len(specs) != 6 {
		t.Fatalf("应有 6 个自进化工具，got %d", len(specs))
	}
	want := []string{"plugin_list", "plugin_write", "plugin_delete", "plugin_reload", "restart_self", "deepseek_code"}
	for i, s := range specs {
		if s.Name != want[i] {
			t.Errorf("第 %d 个工具名 = %q，期望 %q", i, s.Name, want[i])
		}
		if s.Desc == "" || len(s.Desc) > 60 {
			t.Errorf("%s 描述为空或超 60 字: %d", s.Name, len(s.Desc))
		}
		if s.Exec == nil {
			t.Errorf("%s 没有 Exec", s.Name)
		}
		p, ok := s.Params["type"].(string)
		if !ok || p != "object" {
			t.Errorf("%s schema 不是 object", s.Name)
		}
		if _, ok := s.Params["properties"]; !ok {
			t.Errorf("%s schema 缺 properties", s.Name)
		}
	}
}

// 宿主未启用时，所有工具都要返回人话说明，绝不 panic。
func TestSelfEvolveToolsNotReady(t *testing.T) {
	specs := SelfEvolveTools(nil)
	for _, s := range specs {
		out, err := s.Exec(toolContext{}, json.RawMessage(`{}`))
		if err != nil {
			t.Errorf("%s 未启用时报错: %v", s.Name, err)
		}
		if out == "" {
			t.Errorf("%s 未启用时返回空", s.Name)
		}
	}
}

// plugin_write 的 name 校验必须在发给宿主之前拦住（别让路径穿越进宿主）。
func TestPluginWriteRejectsBadName(t *testing.T) {
	called := false
	d, _ := newFakeHost(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{"ok":true,"tools":[]}`))
	})
	specs := SelfEvolveTools(d)
	var write ToolSpec
	for _, s := range specs {
		if s.Name == "plugin_write" {
			write = s
		}
	}
	_, err := write.Exec(toolContext{}, json.RawMessage(`{"name":"../evil","code":"x"}`))
	if err == nil {
		t.Error("路径穿越名应被拒")
	}
	if called {
		t.Error("非法名不该发给宿主")
	}
}
