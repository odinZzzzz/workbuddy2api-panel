package qqbot

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Fixed operations only: no caller-supplied commands, paths, URLs or arbitrary patches.
func (b *Bridge) selfDiagnose(tc toolContext, args json.RawMessage) (string, error) {
	var in struct {
		Repair bool `json:"repair"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", err
	}
	if tc.ev == nil || tc.ev.MessageType != "private" || tc.ev.UserID != 941628696 {
		return "", fmt.Errorf("请由管理员私聊调用诊断，避免公开运行信息")
	}
	cfg := b.cfg()
	result := map[string]any{"model": cfg.Model, "checks": map[string]any{}, "repairs": []string{}, "limits": "仅检查固定本机服务和字体；不重启、不发消息、不改模型/自省/回复概率。历史错误不等于当前故障。"}
	checks := result["checks"].(map[string]any)
	for name, endpoint := range map[string]string{"gateway": cfg.GatewayBase, "onebot": cfg.OneBotAPI, "cordis": cfg.CordisHost} {
		u, e := url.Parse(endpoint)
		if e != nil || u.Hostname() != "127.0.0.1" {
			checks[name] = "未检查：非固定回环服务"
			continue
		}
		suffix := "/healthz"
		if name == "onebot" {
			suffix = "/get_status"
		}
		if name == "cordis" {
			suffix = "/health"
		}
		u.Path = suffix
		u.RawQuery = ""
		u.User = nil
		client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, _ := http.NewRequest("GET", u.String(), nil)
		if name == "onebot" && cfg.OneBotToken != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.OneBotToken)
		}
		resp, e := client.Do(req)
		if e != nil {
			checks[name] = "连接失败或超时"
			continue
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, 65536))
		resp.Body.Close()
		row := map[string]any{"http_status": resp.StatusCode}
		if e == nil && name == "onebot" {
			var d struct {
				Data struct {
					Online bool `json:"online"`
					Good   bool `json:"good"`
				} `json:"data"`
			}
			if json.Unmarshal(raw, &d) == nil {
				row["online"] = d.Data.Online
				row["good"] = d.Data.Good
			}
		}
		checks[name] = row
	}
	_, fontErr := loadFace(cfg.ChartFont, 17)
	checks["chart_font_usable"] = fontErr == nil
	if fontErr != nil && in.Repair {
		const candidate = "/root/deploy/qqbot/fonts/wqy-zenhei.ttf"
		if _, e := loadFace(candidate, 17); e != nil {
			checks["font_repair"] = "缺少已验证的字体，请补字体；未改配置"
		} else if b.cfgPath == "" {
			checks["font_repair"] = "配置未绑定磁盘路径，未改配置"
		} else {
			old, e := os.ReadFile(b.cfgPath)
			if e != nil {
				return "", fmt.Errorf("读取配置备份失败")
			}
			backup := b.cfgPath + ".bak-selfdoctor-" + time.Now().Format("20060102-150405.000000000")
			if e = os.WriteFile(backup, old, 0600); e != nil {
				return "", fmt.Errorf("配置备份失败")
			}
			// Only patch the font key, preserving all other configuration fields.
			var disk map[string]json.RawMessage
			if json.Unmarshal(old, &disk) != nil {
				return "", fmt.Errorf("配置解析失败")
			}
			disk["chart_font"], _ = json.Marshal(candidate)
			raw, _ := json.MarshalIndent(disk, "", "  ")
			temp := b.cfgPath + ".selfdoctor.tmp"
			if e = os.WriteFile(temp, raw, 0600); e != nil {
				return "", fmt.Errorf("写配置失败，原配置未替换")
			}
			if e = os.Rename(temp, b.cfgPath); e != nil {
				return "", fmt.Errorf("替换配置失败，备份已保留")
			}
			next := b.cfg()
			next.ChartFont = candidate
			b.cfgPtr.Store(&next)
			checks["chart_font_usable"] = true
			result["repairs"] = []string{"chart_font 已备份、持久化并热应用；字体解析已验证，尚未发图验收"}
		}
	}
	// Bounded log tail: expose categories/counts, never raw chats, URLs or credentials.
	if f, e := os.Open("qqbot.log"); e == nil {
		defer f.Close()
		if st, e := f.Stat(); e == nil {
			offset := st.Size() - 65536
			if offset < 0 {
				offset = 0
			}
			f.Seek(offset, 0)
			raw, _ := io.ReadAll(io.LimitReader(f, 65536))
			counts := map[string]int{}
			for _, line := range strings.Split(string(raw), "\n") {
				for _, tag := range []string{"image_invalid", "upstream_timeout", "gateway 429", "gateway 503", "empty_retry", "send failed", "empty_after_cleanup"} {
					if strings.Contains(line, tag) {
						counts[tag]++
					}
				}
			}
			checks["recent_log_tail_categories"] = counts
		}
	}
	out, _ := json.Marshal(result)
	return string(out), nil
}
