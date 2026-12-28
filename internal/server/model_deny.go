package server

// model_deny.go 进程内「模型级黑名单」。
//
// 背景：上游会对某些模型返回 11158「model [x] is not allowed for user type [y]」。
// 这不是账号故障，也不是限流——同一类型的**所有**账号都没有这个模型的权限。
// 旧行为把它归进账号故障 → 冷却换号 → 池子被跑空 → 客户端收到
// 503 no_healthy_account（把"模型不可用"读成"号全挂了"），而且下一次还会再来一遍。
//
// 现在的处理：
//   1. 第一次遇到就把模型拉黑（带 TTL，账号类型升级后可自动恢复）；
//   2. /v1/models 不再列出它 —— 客户端（DSH / Codex 等）根本不会去选；
//   3. 仍然显式请求它时直接 400 + 明确原因，不打上游、不动账号状态。
//
// TTL 取 1 小时：账号类型变更（比如试用转正）通常不会即时发生，但也不该永久拉黑。

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// modelDenyTTL 黑名单条目有效期。
const modelDenyTTL = time.Hour

// modelOfflineTTL 模型「暂时离线」（11166）的避让时长：比权限黑名单短，
// 到期自动复核；模型侧恢复后无需人工处理。
const modelOfflineTTL = 5 * time.Minute

type modelDenyList struct {
	mu    sync.Mutex
	until map[string]time.Time
	ttl   time.Duration
	// path 落盘位置（空 = 纯内存，测试用）。
	//
	// 为什么必须落盘：黑名单是"上游明确说过这类账号没有该模型权限"的事实，
	// 内存版一重启就清空 → /v1/models 又把不可用模型列出来，客户端再撞一次、
	// 池子再被跑空一遍。落盘后重启仍生效，过期时间一并保存。
	path string
}

func newModelDenyList(ttl time.Duration, path string) *modelDenyList {
	if ttl <= 0 {
		ttl = modelDenyTTL
	}
	d := &modelDenyList{until: map[string]time.Time{}, ttl: ttl, path: path}
	d.load()
	return d
}

// load 从磁盘恢复黑名单（忽略已过期项与损坏文件——损坏就当空表，不阻塞启动）。
func (d *modelDenyList) load() {
	if d.path == "" {
		return
	}
	raw, err := os.ReadFile(d.path)
	if err != nil {
		return
	}
	var saved map[string]time.Time
	if err := json.Unmarshal(raw, &saved); err != nil {
		log.Printf("WARN: [server] 模型黑名单文件损坏，按空表启动: %v", err)
		return
	}
	now := time.Now()
	for k, until := range saved {
		if now.Before(until) {
			// 旧版键是裸模型名（无域名）：按历史语义归入 cn。
			d.until[modelDenyKey("", k)] = until
		}
	}
}

// saveLocked 持锁序列化并原子落盘，避免并发拒绝同时写 map / 同一个临时文件。
func (d *modelDenyList) saveLocked() {
	if d.path == "" {
		return
	}
	raw, err := json.Marshal(d.until)
	if err != nil {
		return
	}
	if dir := filepath.Dir(d.path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := d.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("WARN: [server] 写模型黑名单失败: %v", err)
		return
	}
	if err := os.Rename(tmp, d.path); err != nil {
		log.Printf("WARN: [server] 落盘模型黑名单失败: %v", err)
	}
}

// modelDenyKey 归一化为「realm:model」键（统一小写）。
//
// 必须按域隔离：CN 与 Global 的账号体系、模型目录与权限互相独立，
// 实测同一个模型名在一边被拒（11158）不代表另一边也不可用。
// realm 为空时从 model 自带的 cn:/global: 前缀解析；auto: 由 modelPlan 分域判断。
func modelDenyKey(realm, model string) string {
	m := strings.TrimSpace(strings.ToLower(model))
	r := strings.ToLower(strings.TrimSpace(realm))
	if i := strings.IndexByte(m, ':'); i > 0 {
		switch p := m[:i]; p {
		case "cn", "global":
			if r == "" {
				r = p
			}
			m = m[i+1:]
		}
	}
	if m == "" {
		return ""
	}
	if r == "" {
		r = "cn"
	}
	return r + ":" + m
}

// Deny 拉黑一个模型（按域隔离，含过期时间）。
func (d *modelDenyList) Deny(realm, model string) {
	k := modelDenyKey(realm, model)
	if k == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.until[k] = time.Now().Add(d.ttl)
	d.saveLocked()
}

// Denied 该模型在指定域是否处于拉黑期。
func (d *modelDenyList) Denied(realm, model string) bool {
	k := modelDenyKey(realm, model)
	if k == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	until, ok := d.until[k]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(d.until, k) // 顺手清过期项，避免表无界增长
		return false
	}
	return true
}

// List 当前生效的黑名单（按名排序，供面板/日志展示）。
func (d *modelDenyList) List() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	out := make([]string, 0, len(d.until))
	for k, until := range d.until {
		if now.After(until) {
			delete(d.until, k)
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
