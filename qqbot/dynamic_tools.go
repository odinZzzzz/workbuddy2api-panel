package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// dynamic_tools.go —— 把手机上的 Cordis 插件宿主（Node，127.0.0.1:8091）
// 暴露的工具挂进 Go bot，并给模型一套「自进化」工具：
// 自己写插件、自己加工具、自己删、自己重载、自己重启、自己写码。
//
// 为什么是 HTTP 解耦：bot 是静态 Go 二进制，宿主是 Node ESM 进程，
// 两边互不依赖，插件热重载不需要重编 Go。
//
// 全部走 deepseek：写插件的代码生成复用现有网关（b.doChat），
// 不引入任何外部 CLI / 第三方凭据。
const dynamicPrefix = "plugin__"

// DynamicTools 连接 Cordis 插件宿主。baseURL 为空表示禁用（本机会话/测试环境）。
type DynamicTools struct {
	baseURL string
	client  *http.Client
	// invokeTimeout 单次 /invoke 的等待上限。默认 30 秒（手机操作够用）；
	// 让 bot 把任务转交 PC 的 DSH 跑完整 agent 回合时需要调大。
	invokeTimeout time.Duration
}

// DefaultDynamicInvokeTimeout 默认单次动态工具调用上限。
const DefaultDynamicInvokeTimeout = 30 * time.Second

// NewDynamicTools 构造。baseURL 会去掉尾部斜杠。
func NewDynamicTools(baseURL string) *DynamicTools {
	return &DynamicTools{
		baseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		client:        &http.Client{}, // 超时靠每次请求的 context，不设在 client 上
		invokeTimeout: DefaultDynamicInvokeTimeout,
	}
}

// SetInvokeTimeout 调整单次动态工具调用上限（秒）。<=0 时保持默认，避免把等待设成 0。
func (d *DynamicTools) SetInvokeTimeout(seconds int) {
	if d == nil || seconds <= 0 {
		return
	}
	d.invokeTimeout = time.Duration(seconds) * time.Second
}

// Enabled 宿主是否可用。
func (d *DynamicTools) Enabled() bool { return d != nil && d.baseURL != "" }

// do 发一次 HTTP 请求。超时靠 context —— 本地服务慢了就是有问题，不能拖累聊天。
func (d *DynamicTools) do(method, path string, body any, timeout time.Duration) ([]byte, error) {
	if !d.Enabled() {
		return nil, fmt.Errorf("插件宿主未启用（cordis_host 为空）")
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("请求序列化失败: %w", err)
		}
		r = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, d.baseURL+path, r)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 %s%s 失败: %w", d.baseURL, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("读响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("宿主 %s%s 返回 HTTP %d: %s", d.baseURL, path, resp.StatusCode,
			truncateRunes(string(raw), 300))
	}
	return raw, nil
}

// dynamicDef 宿主 /tools 返回的单项。
type dynamicDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// FetchDynamicDefs GET /tools → []ToolDef。
// 只保留 plugin__ 前缀、最多 24 个（防 schema 预算爆掉）；失败返回 error 不 panic。
func (d *DynamicTools) FetchDynamicDefs() ([]ToolDef, error) {
	if !d.Enabled() {
		return nil, nil // 未启用是正常状态，不是错误
	}
	raw, err := d.do(http.MethodGet, "/tools", nil, 1500*time.Millisecond)
	if err != nil {
		return nil, err
	}
	var list []dynamicDef
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("解析 /tools 失败: %w", err)
	}
	out := make([]ToolDef, 0, len(list))
	for _, it := range list {
		if !strings.HasPrefix(it.Name, dynamicPrefix) {
			continue
		}
		if len(out) >= 24 {
			break
		}
		var def ToolDef
		def.Type = "function"
		def.Function.Name = it.Name
		def.Function.Description = it.Description
		if it.Parameters == nil {
			def.Function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		} else {
			def.Function.Parameters = it.Parameters
		}
		out = append(out, def)
	}
	return out, nil
}

// Invoke POST /invoke。ok:false 时把 error 当 Go error 返回；结果截到 8000 字。
func (d *DynamicTools) Invoke(name string, args json.RawMessage) (string, error) {
	if !d.Enabled() {
		return "", fmt.Errorf("插件宿主未启用，调不了 %s", name)
	}
	if len(args) == 0 || !json.Valid(args) {
		args = json.RawMessage("{}")
	}
	body := map[string]any{"name": name, "arguments": args}
	timeout := d.invokeTimeout
	if timeout <= 0 {
		timeout = DefaultDynamicInvokeTimeout
	}
	raw, err := d.do(http.MethodPost, "/invoke", body, timeout)
	if err != nil {
		return "", err
	}
	var res struct {
		OK     bool   `json:"ok"`
		Result string `json:"result"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("解析 /invoke 响应失败: %w", err)
	}
	if !res.OK {
		return "", fmt.Errorf("%s", truncateRunes(res.Error, 1000))
	}
	return truncateRunes(res.Result, 8000), nil
}

// dynamicPost 发一个带 JSON body 的 POST，返回解析后的宽松 map。
// 用于 write/delete/reload —— 这几个的返回字段不固定，交给调用方按需取。
func (d *DynamicTools) dynamicPost(path string, body any, timeout time.Duration) (map[string]any, error) {
	raw, err := d.do(http.MethodPost, path, body, timeout)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("解析 %s 响应失败: %w", path, err)
	}
	return m, nil
}

// ToolSpec 集成本地工具用的四元组（Name/Desc/Params/Exec）。
type ToolSpec struct {
	Name   string
	Desc   string
	Params map[string]any
	Exec   func(tc toolContext, args json.RawMessage) (string, error)
}

func seObj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

// seNotReady 所有工具在宿主未启用时的统一人话说明。
func seNotReady(d *DynamicTools) string {
	if d == nil || !d.Enabled() {
		return "插件引擎没开（cordis_host 为空）。让它先在手机上起来，再试。"
	}
	return ""
}

// seString 从工具参数里取字符串字段。
func seString(args json.RawMessage, key string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(args, &m) != nil {
		return ""
	}
	var s string
	if v, ok := m[key]; ok {
		_ = json.Unmarshal(v, &s)
	}
	return s
}

// validPluginName 插件名校验：只允许 [a-zA-Z0-9_-]，长度 ≤40，拒绝路径穿越。
var rePluginName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func validPluginName(name string) error {
	if name == "" {
		return fmt.Errorf("name 不能为空")
	}
	if strings.ContainsAny(name, "/\\.") || strings.Contains(name, "..") {
		return fmt.Errorf("name 不能包含路径分隔符或 ..")
	}
	if !rePluginName.MatchString(name) {
		return fmt.Errorf("name 只允许字母数字下划线连字符，且不超过 40 字")
	}
	return nil
}

// SelfEvolveTools 返回要挂进 buildTools 的自进化工具组（6 个）。
// 描述全部压到 ≤60 字（schema 有预算，见 toolsize_test.go）。
func SelfEvolveTools(d *DynamicTools) []ToolSpec {
	return []ToolSpec{
		{
			Name:   "plugin_list",
			Desc:   "列出插件引擎里的插件和工具。",
			Params: seObj(map[string]any{}),
			Exec: func(tc toolContext, args json.RawMessage) (string, error) {
				if msg := seNotReady(d); msg != "" {
					return msg, nil
				}
				healthRaw, err := d.do(http.MethodGet, "/health", nil, 1500*time.Millisecond)
				if err != nil {
					return "", err
				}
				var h struct {
					Plugins int      `json:"plugins"`
					Tools   int      `json:"tools"`
					Node    string   `json:"node"`
					Errors  []string `json:"errors"`
				}
				_ = json.Unmarshal(healthRaw, &h)
				defsRaw, err := d.do(http.MethodGet, "/tools", nil, 1500*time.Millisecond)
				if err != nil {
					return "", err
				}
				var list []dynamicDef
				_ = json.Unmarshal(defsRaw, &list)
				var sb strings.Builder
				fmt.Fprintf(&sb, "插件 %d 个，工具 %d 个，node %s。\n", h.Plugins, h.Tools, h.Node)
				for _, it := range list {
					fmt.Fprintf(&sb, "- %s：%s\n", it.Name, truncateRunes(it.Description, 40))
				}
				for _, e := range h.Errors {
					fmt.Fprintf(&sb, "[错误] %s\n", truncateRunes(e, 80))
				}
				if len(list) == 0 {
					sb.WriteString("（还没有插件，可以用 deepseek_code 或 plugin_write 加一个）")
				}
				return sb.String(), nil
			},
		},
		{
			Name: "plugin_write",
			Desc: "写 .mjs 插件并热加载。",
			Params: seObj(map[string]any{
				"name": map[string]any{"type": "string"},
				"code": map[string]any{"type": "string"},
			}, "name", "code"),
			Exec: func(tc toolContext, args json.RawMessage) (string, error) {
				if msg := seNotReady(d); msg != "" {
					return msg, nil
				}
				name := seString(args, "name")
				code := seString(args, "code")
				if err := validPluginName(name); err != nil {
					return "", err
				}
				if code == "" {
					return "", fmt.Errorf("code 不能为空")
				}
				if len(code) > 64<<10 {
					return "", fmt.Errorf("code 超过 64KB")
				}
				m, err := d.dynamicPost("/write", map[string]any{"name": name, "code": code}, 30*time.Second)
				if err != nil {
					return "", err
				}
				var sb strings.Builder
				if e, _ := m["error"].(string); e != "" {
					fmt.Fprintf(&sb, "写进去了，但宿主报错：%s\n", truncateRunes(e, 400))
				}
				sb.WriteString("已写入。工具清单：\n")
				if tools, ok := m["tools"].([]any); ok && len(tools) > 0 {
					for _, t := range tools {
						fmt.Fprintf(&sb, "- %v\n", t)
					}
					sb.WriteString("工具已可直接使用（下一轮对话就能调）。")
				} else {
					sb.WriteString("（暂无新工具，检查 meta/tools/apply 是否写对）")
				}
				return sb.String(), nil
			},
		},
		{
			Name: "plugin_delete",
			Desc: "删掉一个插件并热重载。",
			Params: seObj(map[string]any{
				"name": map[string]any{"type": "string"},
			}, "name"),
			Exec: func(tc toolContext, args json.RawMessage) (string, error) {
				if msg := seNotReady(d); msg != "" {
					return msg, nil
				}
				name := seString(args, "name")
				if err := validPluginName(name); err != nil {
					return "", err
				}
				m, err := d.dynamicPost("/delete", map[string]any{"name": name}, 30*time.Second)
				if err != nil {
					return "", err
				}
				return seFmtReload("已删除", m), nil
			},
		},
		{
			Name:   "plugin_reload",
			Desc:   "重扫插件目录并热重载。",
			Params: seObj(map[string]any{}),
			Exec: func(tc toolContext, args json.RawMessage) (string, error) {
				if msg := seNotReady(d); msg != "" {
					return msg, nil
				}
				m, err := d.dynamicPost("/reload", map[string]any{}, 30*time.Second)
				if err != nil {
					return "", err
				}
				return seFmtReload("已重载", m), nil
			},
		},
		{
			Name:   "restart_self",
			Desc:   "重启 bot 自己。",
			Params: seObj(map[string]any{}),
			Exec: func(tc toolContext, args json.RawMessage) (string, error) {
				// 先把说明返回，再延迟重启 —— 让这条工具结果能落地。
				// 必须走 safeGo（带 recover），这包有过裸 goroutine panic 打挂进程的教训。
				safeGo("restart-self", func() {
					time.Sleep(800 * time.Millisecond)
					if err := restartProcess(); err != nil {
						log.Printf("[qqbot] [restart] 失败: %v", err)
					}
				})
				return "好，我这就滚去重启，几秒后回来。", nil
			},
		},
		{
			Name: "deepseek_code",
			Desc: "让 deepseek 写插件并装上。",
			Params: seObj(map[string]any{
				"prompt": map[string]any{"type": "string"},
				"name":   map[string]any{"type": "string"},
			}, "prompt"),
			Exec: func(tc toolContext, args json.RawMessage) (string, error) {
				if msg := seNotReady(d); msg != "" {
					return msg, nil
				}
				prompt := seString(args, "prompt")
				if strings.TrimSpace(prompt) == "" {
					return "", fmt.Errorf("prompt 不能为空")
				}
				name := seString(args, "name")
				if name == "" {
					name = fmt.Sprintf("gen%d", time.Now().Unix()%100000)
				}
				if err := validPluginName(name); err != nil {
					return "", err
				}
				code, err := deepseekWritePlugin(tc, prompt, name)
				if err != nil {
					return "", err
				}
				m, err := d.dynamicPost("/write", map[string]any{"name": name, "code": code}, 30*time.Second)
				if err != nil {
					return "", err
				}
				var sb strings.Builder
				fmt.Fprintf(&sb, "deepseek 写好了插件 %s 并装上。\n", name)
				if e, _ := m["error"].(string); e != "" {
					fmt.Fprintf(&sb, "宿主提示：%s\n", truncateRunes(e, 300))
				}
				if tools, ok := m["tools"].([]any); ok && len(tools) > 0 {
					sb.WriteString("新工具：\n")
					for _, t := range tools {
						fmt.Fprintf(&sb, "- %v\n", t)
					}
					sb.WriteString("下一轮对话就能直接调。")
				} else {
					sb.WriteString("但没注册出新工具，可能代码格式不对，可以 plugin_list 看看 errors。")
				}
				return sb.String(), nil
			},
		},
	}
}

// seFmtReload 把 reload/delete 返回的 added/removed/errors 格式化成几行。
func seFmtReload(title string, m map[string]any) string {
	var sb strings.Builder
	sb.WriteString(title + "。")
	if a, ok := m["added"].([]any); ok && len(a) > 0 {
		fmt.Fprintf(&sb, "新增 %d 个工具", len(a))
		for _, t := range a {
			fmt.Fprintf(&sb, " %v", t)
		}
		sb.WriteString("。")
	}
	if r, ok := m["removed"].([]any); ok && len(r) > 0 {
		fmt.Fprintf(&sb, "移除 %d 个工具。", len(r))
	}
	if e, ok := m["errors"].([]any); ok && len(e) > 0 {
		for _, x := range e {
			fmt.Fprintf(&sb, "\n[错误] %v", truncateRunes(fmt.Sprint(x), 120))
		}
	}
	return sb.String()
}

// reCodeFence 提取 markdown 代码块（```js ... ```）。
var reCodeFence = regexp.MustCompile("(?s)```(?:js|javascript|mjs)?\\s*\\n?(.*?)```")

// deepseekWritePlugin 调现有 deepseek 网关生成 .mjs 源码，剥掉可能的解释文字。
func deepseekWritePlugin(tc toolContext, prompt, name string) (string, error) {
	if tc.b == nil {
		return "", fmt.Errorf("当前会话没有 Bridge，生成不了代码")
	}
	// 反引号不能出现在 raw string 里（会提前终止），用变量传三个反引号。
	fence := "`" + "`" + "`"
	spec := fmt.Sprintf(`你要给一个 Node 18 ESM 插件宿主写一个插件文件 %s.mjs。
用户需求：%s

插件格式（必须严格照做，只输出代码，别写解释）：
export const meta = { name: '%s', description: '一句话' }
export const tools = [
  { name: '工具名', description: '做什么', parameters: { type:'object', properties:{ /* 参数 */ }, required:[] } }
]
export function apply(ctx, api) {
  api.register('工具名', async (args) => { /* 返回字符串 */ })
}

规则：
- meta.name 必须等于 %s
- 只用 node: 内置模块（os/fs/path/child_process/http/url），不要引第三方包
- 每个 tools[] 声明的工具都要在 apply 里 api.register，实现必须是 async 函数且返回字符串
- 不要写 import 第三方包、不要写 DOM、不要读取任何密钥
- 代码用 %sjs 包起来，或者直接给纯代码，别加前后说明`, name, prompt, name, name, fence)

	resp, err := tc.b.doChat([]chatMsg{{Role: "user", Content: spec}}, nil)
	if err != nil {
		return "", fmt.Errorf("deepseek 生成代码失败: %w", err)
	}
	code := strings.TrimSpace(resp.Content)
	if m := reCodeFence.FindStringSubmatch(code); len(m) > 1 {
		code = strings.TrimSpace(m[1])
	}
	if !strings.Contains(code, "export") {
		return "", fmt.Errorf("deepseek 没给出有效插件代码：%s", truncateRunes(code, 200))
	}
	if len(code) > 64<<10 {
		return "", fmt.Errorf("生成的代码超过 64KB")
	}
	return code, nil
}
