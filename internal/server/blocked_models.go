package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ModelBlocklist 是运维显式配置的屏蔽表。启动后只读，独立于上游错误的 TTL 缓存。
type ModelBlocklist struct {
	ids map[string]bool
}

// LoadModelBlocklist 从 state_file 同目录读取 ["cn:foo", "global:bar"]。
// 旧部署没有该文件时保持原行为；已有文件损坏时不可静默放开限制。
func LoadModelBlocklist(path string) (ModelBlocklist, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ModelBlocklist{}, nil
	}
	if err != nil {
		return ModelBlocklist{}, err
	}
	var entries []string
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return ModelBlocklist{}, fmt.Errorf("%s: expected JSON array of realm:model strings", path)
	}
	ids := make(map[string]bool, len(entries))
	for i, entry := range entries {
		realm, bare, _ := strings.Cut(strings.ToLower(strings.TrimSpace(entry)), ":")
		if (realm != "cn" && realm != "global") || bare == "" || strings.ContainsAny(bare, ":*? \t\r\n") {
			return ModelBlocklist{}, fmt.Errorf("%s: entry %d must be an exact cn:model or global:model", path, i+1)
		}
		ids[modelDenyKey(realm, bare)] = true
	}
	return ModelBlocklist{ids: ids}, nil
}

// modelExclusion 同时用于目录与请求。价格为零不是无权限的证据。
func (h *Handler) modelExclusion(realm, bare string) string {
	switch {
	case h.cfg.BlockedModels.ids[modelDenyKey(realm, bare)]:
		return "model_unavailable"
	case h.modelDeny != nil && h.modelDeny.Denied(realm, bare):
		return "model_not_allowed"
	case h.modelOffline != nil && h.modelOffline.Denied(realm, bare):
		return "model_offline"
	default:
		return ""
	}
}

// ModelVisible 让面板的实时查询与 API 的缓存目录共享同一判据。
// 临时账号级退避仅影响目录；实际请求由 pool 判定，保留精确的恢复时间。
func (h *Handler) ModelVisible(realm, bare string) bool {
	return h.modelExclusion(realm, bare) == "" &&
		(h.cfg.Pool == nil || !h.cfg.Pool.ModelBlockedRealm(realm, bare).Blocked)
}

// modelPlan 在选号前逐域排除，auto: 只走剩余域。resolveModelPlan 返回请求私有切片。
func (h *Handler) modelPlan(model string) (realms []string, bare, reason string) {
	candidates, bare := resolveModelPlan(model, h.cfg.RealmPriority)
	realms = candidates[:0]
	for _, realm := range candidates {
		if excluded := h.modelExclusion(realm, bare); excluded != "" {
			// 全部不可用时，只要有暂时离线的候选，客户端仍可稍后重试。
			if reason == "" || excluded == "model_offline" {
				reason = excluded
			}
			continue
		}
		realms = append(realms, realm)
	}
	if len(realms) > 0 {
		reason = ""
	}
	return realms, bare, reason
}
