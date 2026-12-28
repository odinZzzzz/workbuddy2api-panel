package server

import (
	"net/http"
	"runtime"
	"runtime/debug"
	"strings"
)

// BuildInfo 网关构建信息，经 GET /version 透出。
//
// 目的：区分"改了代码"和"线上真的跑着这份代码"。之前出现过线上二进制与工作区
// 不一致、以及把已上线的改动误判为未部署的情况——/version 直接给出编译期注入的
// 提交号、构建时间与关键特性开关，部署后一次请求即可核对。
type BuildInfo struct {
	Version   string   `json:"version"`
	Commit    string   `json:"commit"`
	Dirty     bool     `json:"dirty"`
	BuildTime string   `json:"build_time,omitempty"`
	GoVersion string   `json:"go_version,omitempty"`
	Platform  string   `json:"platform,omitempty"`
	Features  []string `json:"features,omitempty"`
}

// normalized 补齐未显式提供的字段（从 Go 构建元数据读取 VCS 信息）。
func (b BuildInfo) normalized() BuildInfo {
	if b.Version == "" {
		b.Version = "dev"
	}
	if b.GoVersion == "" {
		b.GoVersion = runtime.Version()
	}
	if b.Platform == "" {
		b.Platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	if b.Commit == "" {
		if info, ok := debug.ReadBuildInfo(); ok && info != nil {
			for _, s := range info.Settings {
				switch s.Key {
				case "vcs.revision":
					b.Commit = s.Value
				case "vcs.modified":
					b.Dirty = strings.EqualFold(s.Value, "true")
				}
			}
			if b.Version == "dev" && info.Main.Version != "" && info.Main.Version != "(devel)" {
				b.Version = info.Main.Version
			}
		}
	}
	if b.Commit == "" {
		b.Commit = "unknown"
	}
	return b
}

// version 无需鉴权：只暴露构建标识与特性开关，不含任何凭据或运行状态。
func (h *Handler) version(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.cfg.Build.normalized())
}
