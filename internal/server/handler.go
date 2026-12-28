// Package server 暴露 OpenAI 兼容 HTTP 接口，内部驱动 pool 挑号 + upstream 转发。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"runtime/debug"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/httpauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/prompt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/tokenstore"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// Config handler 依赖。
type Config struct {
	Pool      *pool.Pool
	Upstream  *upstream.Client
	APIKey    string // 空 = 不鉴权（静态值；与 Live 同时给出时 Live 优先）
	MaxRotate int    // 单请求最多换号次数，默认 3
	// Session 会话粘性路由器（可选；nil = 关闭粘性，纯 Pick 轮换）。
	Session *session.Router
	// StickyCount 返回当前粘性会话绑定数（供 /status）；nil 时报告 0。
	StickyCount func() int
	// RedisMode 观测字段（"upstash" / "noop"），供 /status 透出。
	RedisMode    string
	SoftCooldown time.Duration // 429/限流文案软冷却基数，默认 600s（连续触发指数退避，封顶 soft_rate_max）
	RefreshSkew  time.Duration // token 提前刷新窗口，默认 10m

	// Panel 管理面板 handler（可选；nil = 不挂载）。挂载在 /panel/ 前缀下，
	// 面板自带 Bearer 鉴权（同一 api_key）与内嵌静态资源，主路由只做转发。
	Panel http.Handler

	// Live 运行期可变配置（面板在线改 api_key / soft_rate / 脱敏开关时立即生效）。
	// nil 时回退静态字段（测试与裸用场景）。
	Live *livecfg.Holder

	// ModelDenyPath 模型黑名单落盘路径（空 = 纯内存，重启即清）。
	// 由 main 按 state_file 同目录的 model_deny.json 传入。
	ModelDenyPath string
	// BlockedModels 按域持久屏蔽的模型，优先于临时冷却。
	BlockedModels ModelBlocklist

	// PromptMode "custom"（网关用自有提示词替换 system）/ "passthrough"（透传）。
	PromptMode string
	// PromptText custom 模式下注入的系统提示词文本（来自 config.PromptText）。
	PromptText string
	// PromptDegradeTTL 提示词降级窗口时长（config prompt.degrade_ttl，默认 30m）。
	// 0 = 到次日 00:00 CST 的旧语义；>0 = 自愈窗口（到期回 passthrough 试探）。
	PromptDegradeTTL time.Duration

	// Tokens 多令牌库（可选；nil = 只有全局 api_key 生效，行为与旧版一致）。
	// 令牌命中的请求会把积分/请求数记到该令牌上，并按 allowed_models 做模型白名单。
	Tokens *tokenstore.Store

	// AnthropicDefaultModel / AnthropicAliases 供 /v1/messages 做模型名映射：
	// Anthropic 系客户端（Claude Code 等）发的是 claude-* 原生命名，上游没有这些
	// 模型，需要改写成网关真实模型 id。Aliases 精确命中优先，其次 claude-* 前缀
	// 回落到 DefaultModel；都没配置则原样透传（见 anthropic.go）。
	AnthropicDefaultModel string
	AnthropicAliases      map[string]string

	// GlobalEnabled global realm 路由开关（config global.enabled，缺省 true）。
	// handler 侧第三道闸（与 main 注入 auth 开关、upstream.GlobalEnabled 呼应）：
	// false（显式逃生门）时即便 auth realm=global 也不提供 global: 模型名
	// （modelList 不列 global 名单）。
	GlobalEnabled bool

	// RealmPriority 跨域路由（auto: 前缀）的候选域优先级，默认 ["global","cn"]。
	// 来自 config 的 pool.realm_priority；为空时用 server.DefaultRealmPriority。
	RealmPriority []string

	// Usage 逐请求用量记录器（可选；nil = 不记录）。
	// 在 recordAttempt 这一唯一汇聚点调用，因此流式/非流式、成功/失败都会计入，
	// 且与 pool 的每账号累计器同源，两条口径不会漂移。
	Usage *usage.Recorder

	// RequestLog 请求指标与脱敏 JSONL 归档（可选；nil = 不记录）。
	RequestLog *reqlog.Recorder

	// RecordClientInfo 是否在请求日志里记录调用来源（客户端 IP / User-Agent）。
	// 来自 logging.request_client_info（缺省 true）；关闭时 reqlog 事件的来源字段
	// 保持为空，归档与面板都不出现来源信息。
	RecordClientInfo bool

	// Repair 11-128 保真修复阶梯配置（缺省值见 defaultRepair*；零值 = 关闭阶梯，
	// 退回"一次 400 直接降级"的老行为）。
	Repair repairConfig

	// Build 构建信息（/version 输出；零值时只报 "dev" + Go 构建元数据）。
	Build BuildInfo
}

// loadLive 返回当前运行期快照；Live 为 nil 时用静态字段合成。
func (h *Handler) loadLive() livecfg.Snapshot {
	if h.cfg.Live != nil {
		return h.cfg.Live.Load()
	}
	return livecfg.Snapshot{
		APIKey:           h.cfg.APIKey,
		SoftCooldown:     h.cfg.SoftCooldown,
		RecordClientInfo: h.cfg.RecordClientInfo,
	}
}

// softCooldown 返回当前生效的软冷却基数（热改优先，<=0 回退默认）。
func (h *Handler) softCooldown() time.Duration {
	if d := h.loadLive().SoftCooldown; d > 0 {
		return d
	}
	if h.cfg.SoftCooldown > 0 {
		return h.cfg.SoftCooldown
	}
	return 600 * time.Second
}

// notFoundCooldown 上游 404 的固定短冷却时长。
// 与 SoftCooldown 分流的原因：404 是上游**偶发**路径缺失，不是"本账号在限流"，
// 若共用 soft_rate（600s 起 + 指数升级），一次偶发 404 会把好账号罚 10 分钟并逐次加倍。
// 故固定 60s 防雪崩即可，不随 soft_rate 配置、也不参与软退避指数。
const notFoundCooldown = 60 * time.Second

// ServiceName 网关身份标识。经 /healthz 响应体 service 字段与 X-Service 头同时透出：
// 宿主（如 workbuddy-switch 托管网关子进程）探测同端口的旧服务/其他服务时，对方即使
// 返回 2xx 也不带本标识，宿主据此可识别"假成功"。
const ServiceName = "workbuddy2api"

// maxClientBodyBytes 客户端请求体上限（256MB）。
//
// 背景：上游对齐时曾移除过 max_body_mb（截断 body 会让上游报 unmarshal 400，
// 反而冤枉账号，issue #41）。但"完全不设上限"意味着单个超大 body 能直接 OOM 掉
// 整个进程。折中：上限设到远超任何正常请求（多图 + 长上下文通常 <10MB），
// 只在异常/恶意输入时生效，并且明确回 413 而不是截断。
var maxClientBodyBytes int64 = 256 << 20

// Handler 主路由。
type Handler struct {
	cfg     Config
	mux     *http.ServeMux
	degrade degradeGate
	// repair 11-128 保真修复阶梯（L0 结构归位 / L2 拆句 / L3 搬家 / L4 局部降级）
	// 与段指纹记忆。repair.enabled=false 时退化为旧的一次性降级行为。
	repair *repairLadder
	// wafIP WAF IP 级拦截状态机（fail-fast，wafip.go）：短窗多号 WAF 403 →
	// 激活期轮转遇 WAF 403 直接终止（不放大请求量）。进程内状态、重启清零。
	wafIP wafIPGate
	// modelDeny 模型级黑名单（model_deny.go）：上游 11158「模型对当前账号类型不可用」
	// 时拉黑该模型，既不再列进 /v1/models，也直接 400 拒绝——不罚号、不换号。
	modelDeny *modelDenyList
	// modelOffline 模型「暂时离线」（11166）避让表：按域隔离、短 TTL，到期自动复核。
	modelOffline *modelDenyList
}

// NewHandler 构建 handler。
func NewHandler(cfg Config) *Handler {
	if cfg.MaxRotate <= 0 {
		cfg.MaxRotate = 3
	}
	if cfg.SoftCooldown <= 0 {
		cfg.SoftCooldown = 600 * time.Second // 软限流基数（连续触发按指数退避放大）
	}
	if cfg.RefreshSkew <= 0 {
		cfg.RefreshSkew = 10 * time.Minute
	}
	if cfg.PromptMode == "" {
		cfg.PromptMode = "custom" // 缺省 custom：网关自有提示词
	}
	h := &Handler{
		cfg:          cfg,
		mux:          http.NewServeMux(),
		modelDeny:    newModelDenyList(modelDenyTTL, cfg.ModelDenyPath),
		modelOffline: newModelDenyList(modelOfflineTTL, ""),
	}
	// 降级粒度：按 (realm, seg) 桶 + 短 TTL（缺省 30m），并允许 realm 级兜底。
	ttl := cfg.Repair.DegradeTTL
	if ttl == 0 {
		// 零值 = 未配置 → 用缺省 30m（"锁到次日"的老行为要显式配 degrade_ttl:"day"）。
		ttl = defaultDegradeTTL
	}
	if ttl < 0 {
		ttl = 0 // 负值 = 显式要求"到次日 00:00"的老语义
	}
	h.degrade.configure(ttl, cfg.Repair.FallbackTTL, cfg.Repair.FallbackThreshold)
	h.repair = newRepair(cfg.Repair)
	h.mux.HandleFunc("POST /v1/chat/completions", h.withAuth(h.chatCompletions))
	// Responses API 兼容层（Codex 0.165+ 只发这个端点）：内部翻译成 chat 请求体，
	// 复用同一条治理链路（选号/轮转/熔断/粘性/脱敏/工具标记还原），见 responses.go。
	h.mux.HandleFunc("POST /v1/responses", h.withAuth(h.responses))
	// Anthropic Messages 兼容层（Claude Code / cc-switch 的 claude 通道）：
	// 鉴权同时接受 Authorization: Bearer 与 x-api-key，见 anthropic.go。
	h.mux.HandleFunc("POST /v1/messages", h.withAuthAPIKey(h.anthropicMessages))
	h.mux.HandleFunc("POST /v1/messages/count_tokens", h.withAuthAPIKey(h.anthropicCountTokens))
	h.mux.HandleFunc("GET /v1/models", h.withAuth(h.models))
	h.mux.HandleFunc("GET /status", h.withAuth(h.status))
	// /v1/ 兜底：未实现的端点回 501 并列出本网关支持的端点。
	// 为什么不用默认 404：很多客户端把 404 当成"网关挂了"或"地址填错"，
	// 而实际是"这个协议本网关不提供"（如 /v1/embeddings）。501 + 清单让
	// 调用方一眼看出该换哪个端点，而不是反复重试。
	h.mux.HandleFunc("/v1/", h.withAuth(h.notImplemented))
	h.mux.HandleFunc("GET /healthz", h.healthz)
	h.mux.HandleFunc("GET /version", h.version)
	if cfg.Panel != nil {
		h.mux.Handle("/panel/", cfg.Panel) // /panel → /panel/ 由 ServeMux 自动重定向
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	inference := path == "/v1/chat/completions" || path == "/v1/responses" || path == "/v1/messages"
	if h.cfg.RequestLog != nil && r.Method == http.MethodPost && inference {
		trace := &requestTrace{id: reqlog.NewRequestID(), start: time.Now(), path: path}
		if h.loadLive().RecordClientInfo {
			trace.captureClientInfo(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), requestTraceKey{}, trace))
		obs := &responseObserver{ResponseWriter: w}
		w.Header().Set("X-Request-Id", trace.id)
		h.cfg.RequestLog.Begin()
		defer func() {
			status := obs.status
			if status == 0 {
				status = http.StatusOK
			}
			h.cfg.RequestLog.Record(trace.event(status))
		}()
		h.serveSafely(obs, r)
		return
	}
	h.serveSafely(w, r)
}

// serveSafely 执行路由，并兜住 handler 里的 panic。
//
// 为什么必须有：Go 的 net/http 只会在每个连接上 recover 后**直接断开连接**——
// 客户端拿到的是一次无响应的连接重置（有的 SDK 会当成网络错误无限重试），
// 面板/监控也看不到任何错误。作为中转站，任何一处 nil map / 越界 / 第三方库
// panic 都不该表现成"网络故障"，而应该是明确的 500 + 可检索的堆栈。
// 注意：若响应头已发出（流式已开流），这里改不了状态码，只能记录并让连接收尾。
func (h *Handler) serveSafely(w http.ResponseWriter, r *http.Request) {
	defer func() {
		rec := recover()
		if rec == nil {
			return
		}
		// http.ErrAbortHandler 是 net/http 约定用来静默中断响应的哨兵值，不当作 bug。
		if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
			return
		}
		log.Printf("ERR: [server] panic in %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
		if tw, ok := w.(*responseObserver); ok && tw.status != 0 {
			// 已经开流：无法再写错误信封，直接终止本次响应。
			return
		}
		writeOpenAIError(w, http.StatusInternalServerError, "internal_error",
			"gateway internal error (panic); 已记录堆栈，请把时间点与 X-Request-Id 报给运维")
	}()
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, status, code, msg := h.authorize(r)
		if status != 0 {
			traceError(r, code)
			writeOpenAIError(w, status, code, msg)
			return
		}
		if tok != nil {
			// 令牌级限流：rpm / 并发上限（0 = 不限）。被拒回 429 + Retry-After，
			// 让客户端退避而不是重试风暴（重试风暴会进一步挤占共享账号池）。
			if h.cfg.Tokens != nil {
				release, lerr := h.cfg.Tokens.Acquire(tok.ID)
				if lerr != nil {
					w.Header().Set("Retry-After", "60")
					code, msg := rateLimitReason(lerr)
					traceError(r, code)
					writeOpenAIError(w, http.StatusTooManyRequests, code, msg)
					return
				}
				defer release()
			}
			r = r.WithContext(context.WithValue(r.Context(), tokenCtxKey{}, tok))
		}
		next(w, r)
	}
}

// tokenCtxKey 请求级令牌上下文键：命中的令牌挂在 request context 上，供模型白名单
// 与用量记账使用（nil = 本次请求走的是全局 api_key 或未启用鉴权）。
type tokenCtxKey struct{}

// tokenFrom 取本次请求命中的令牌（可能为 nil）。
func tokenFrom(r *http.Request) *tokenstore.Token {
	if v, ok := r.Context().Value(tokenCtxKey{}).(*tokenstore.Token); ok {
		return v
	}
	return nil
}

// authorize 统一鉴权入口：先认全局 api_key（向后兼容），再查令牌库。
//
// 返回 (令牌, 0, "", "") 表示放行；status != 0 表示拒绝，调用方按 code/msg 回错。
// 令牌被拒的原因要区分开（禁用 / 过期 / 配额用尽），否则用户只看到一句
// invalid_api_key，根本不知道是"key 错了"还是"额度用完了"。
func (h *Handler) authorize(r *http.Request) (*tokenstore.Token, int, string, string) {
	globalKey := h.loadLive().APIKey
	if globalKey == "" && h.cfg.Tokens == nil {
		return nil, 0, "", "" // 未启用鉴权（旧语义：空 api_key 直接放行）
	}
	if globalKey != "" && httpauth.VerifyAPIKey(r, globalKey) {
		return nil, 0, "", "" // 全局密钥：放行且不记账
	}
	if h.cfg.Tokens != nil {
		tok, err := h.cfg.Tokens.Authenticate(httpauth.PresentedKey(r))
		switch {
		case err == nil:
			return tok, 0, "", ""
		case errors.Is(err, tokenstore.ErrDisabled):
			return nil, http.StatusUnauthorized, "token_disabled", "this API key has been disabled"
		case errors.Is(err, tokenstore.ErrExpired):
			return nil, http.StatusUnauthorized, "token_expired", "this API key has expired"
		case errors.Is(err, tokenstore.ErrQuotaExceeded):
			return nil, http.StatusTooManyRequests, "token_quota_exceeded", "this API key has reached its credit quota"
		}
	}
	return nil, http.StatusUnauthorized, "invalid_api_key", "missing or invalid API key"
}

// withAuthAPIKey 用于 Anthropic 协议端点：同时接受 Authorization: Bearer 与
// x-api-key（Claude 系 SDK 用后者）。错误信封也按 Anthropic 形状返回，
// 否则 Claude Code 只会看到一句无法解析的 JSON。
func (h *Handler) withAuthAPIKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, status, code, msg := h.authorize(r)
		if status != 0 {
			traceError(r, code)
			// 用「类别 + code」的信封：客户端按 error.type 决定重登/退避。
			writeAnthropicErrorCoded(w, status, code, msg)
			return
		}
		if tok != nil {
			if h.cfg.Tokens != nil {
				release, lerr := h.cfg.Tokens.Acquire(tok.ID)
				if lerr != nil {
					w.Header().Set("Retry-After", "60")
					lcode, lmsg := rateLimitReason(lerr)
					traceError(r, lcode)
					writeAnthropicErrorCoded(w, http.StatusTooManyRequests, lcode, lmsg)
					return
				}
				defer release()
			}
			r = r.WithContext(context.WithValue(r.Context(), tokenCtxKey{}, tok))
		}
		next(w, r)
	}
}

// supportedEndpoints 本网关实现的端点清单（501 兜底时回给客户端）。
var supportedEndpoints = []string{
	"POST /v1/chat/completions",
	"POST /v1/responses",
	"POST /v1/messages",
	"POST /v1/messages/count_tokens",
	"GET /v1/models",
	"GET /status",
	"GET /healthz",
}

// notImplemented 处理 /v1/ 下未实现的端点。
func (h *Handler) notImplemented(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error": map[string]any{
			"code":      "not_implemented",
			"message":   r.Method + " " + r.URL.Path + " 本网关未实现（支持的端点见 supported）",
			"supported": supportedEndpoints,
		},
	})
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	total, healthy, _, _, _ := h.cfg.Pool.CountsDetailed()
	// 用 ServableNow 判定：healthy>0 但全占满在途时 chat 会 503，探活必须同口径，
	// 否则负载均衡器会把流量持续打进无法受理的实例。
	status := http.StatusOK
	if !h.cfg.Pool.ServableNow() {
		status = http.StatusServiceUnavailable
	}
	// realm_servable 域可服务维度：不改判活语义（存在性探活保持不变），
	// 只新增 CN/global 各自可达性供双域部署运维观察（任一域不可用单独告警）。
	realmServable := map[string]bool{
		"cn":     h.cfg.Pool.ServableForRealm("cn"),
		"global": h.cfg.Pool.ServableForRealm("global"),
	}
	// 恒无鉴权（负载均衡/编排探活只需 2xx/503 语义），身份靠 service 字段 + X-Service 头双保险。
	w.Header().Set("X-Service", ServiceName)
	writeJSON(w, status, map[string]any{
		"healthy":        healthy,
		"total":          total,
		"service":        ServiceName,
		"realm_servable": realmServable,
	})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	redisMode := h.cfg.RedisMode
	if redisMode == "" {
		redisMode = "noop"
	}
	// cost_explore 探索台账（issue #136 §5 可观测性）：累计探索事件数 + 各
	// (域, 模型) 的最近探索时刻（键 "realm|model"）。与 accounts[].model_costs
	// 行对照即可读出「探索→毕业」全链路（单一事实来源，不做双表示）。零回归只增键。
	exploreEvents, exploreLast := h.cfg.Pool.CostExploreStatus()
	// 提示词降级状态：降级期意味着「出站 system prompt 已被静默换掉」，
	// 客户端只会表现为模型变笨。此键让运维一眼看到「今天是不是在降级」。
	degradeActive, degradeUntil := h.degrade.Snapshot()
	var degradeUntilAny any
	if degradeActive {
		degradeUntilAny = degradeUntil
	}
	// 逐作用域明细：为空时写 null（面板按"有没有数组"决定是否显示提示条）。
	var scopesAny any
	if scopes := h.degrade.Scopes(); len(scopes) > 0 {
		scopesAny = scopes
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":       h.cfg.Pool.List(),
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
		// realm_totals 按域分组的计数汇总（双 realm 并存时运维一眼看到各域可用性）：
		// 只新增字段，既有 total/healthy/cooling/disabled/in_flight_full 汇总键不变（零回归）。
		"realm_totals": map[string]map[string]int{
			"cn":     countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("cn")),
			"global": countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("global")),
		},
		"sticky_sessions": sticky,
		"redis_mode":      redisMode,
		// model_locks 当前有未过期模型级限流的 (域, 模型) 全清单：账号池视图回答
		// 「哪些号不能用」，本键回答「哪些模型不能用、锁了几个号、还要锁多久」。
		// 与 ModelBlocked（请求失败时的单模型判定）互补；无锁时为 null。零回归只增键。
		"model_locks": h.cfg.Pool.ModelLockView(),
		// credit_floor 生效的积分保底值（0 = 关闭）。与 accounts[].credits +
		// model_costs 对照即可判定「某号为何对某模型不出票」。零值也显式写出
		// （运维口径：缺失会让人误以为没记录）。
		"credit_floor": h.cfg.Pool.CreditFloor(),
		// cost_explore 事件与 per-model 时间戳（时间值由 encoding/json 写 RFC3339）。
		"cost_explore": map[string]any{
			"events_total": exploreEvents,
			"per_model":    exploreLast,
		},
		// degrade_active / degrade_until 提示词降级窗口（进程内存，重启清零；
		// 未降级时 active=false、until=null）。零回归：只增键。
		"degrade_active": degradeActive,
		"degrade_until":  degradeUntilAny,
		// degrade_scopes 逐个作用域（realm + 段指纹 + 到期时刻）。旧实现只有一个
		// 进程级 until，看不出"是谁在降级、影响多大"；分段后运维能直接定位到
		// 具体客户端的 system 指纹段。零回归：只增键。
		"degrade_scopes": scopesAny,
		// repair_active 修复阶梯是否启用（面板据此决定是否显示灌库入口）。
		"repair_active": h.repair.Enabled(),
	})
}

// DegradeScopes 返回当前全部降级作用域（供面板 /overview 展示）。
func (h *Handler) DegradeScopes() []DegradeScope { return h.degrade.Scopes() }

// DegradeClear 清除降级作用域（realm 为空 = 全清；seg 为空 = 清该 realm 全部）。
// 返回清除条数。面板「一键恢复」用：降级是猜测性的，人工确认上游已放行后应当能立刻复位，
// 而不是只能重启进程。
func (h *Handler) DegradeClear(realm, seg string) int { return h.degrade.Clear(realm, seg) }

// RepairMemory 返回段指纹记忆表（未启用时为 nil）。
func (h *Handler) RepairMemory() *repairMemory { return h.repair.Memory() }

// DegradeScopesView 降级作用域的展示形态（面板直接渲染，不暴露内部类型）。
func (h *Handler) DegradeScopesView() []map[string]any {
	scopes := h.degrade.Scopes()
	out := make([]map[string]any, 0, len(scopes))
	for _, s := range scopes {
		out = append(out, map[string]any{
			"realm": s.Realm,
			"seg":   s.Seg,
			"until": s.Until,
			// 空的 seg = 该 realm 的全局兜底（多段连续失败后被整体降级）。
			"realm_wide": s.Seg == "",
		})
	}
	return out
}

// RepairMemoryView 段指纹记忆的展示形态（按最近命中倒序）。
func (h *Handler) RepairMemoryView() []map[string]any {
	mem := h.repair.Memory()
	if mem == nil {
		return nil
	}
	entries := mem.Snapshot()
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"realm":  e.Realm,
			"seg":    e.Seg,
			"model":  e.Model,
			"level":  e.Level,
			"hits":   e.Hits,
			"source": e.Source,
			"note":   e.Note,
			"first":  e.First,
			"last":   e.Last,
		})
	}
	return out
}

// RepairMemoryAdd 人工灌库（面板）。(realm, seg) 固定到某一级。
func (h *Handler) RepairMemoryAdd(realm, seg, model, note string, level int) error {
	mem := h.repair.Memory()
	if mem == nil {
		return errRepairMemoryDisabled
	}
	return mem.UpsertManual(realm, seg, model, note, repairLevel(level))
}

// RepairMemoryRemove 删除一条记忆（面板）。
func (h *Handler) RepairMemoryRemove(realm, seg string) error {
	mem := h.repair.Memory()
	if mem == nil {
		return errRepairMemoryDisabled
	}
	return mem.Remove(realm, seg)
}

// DegradeSnapshot 暴露只读降级状态（供面板 /overview 展示）。
//
// 只读：触发仍只发生在 chatCompletions 内部（内容拦截误报），面板不能也不该手动
// 开关降级——那样会把「上游真的拦内容」伪装成「已处理」。
func (h *Handler) DegradeSnapshot() (bool, time.Time) { return h.degrade.Snapshot() }

// countsMapFrom 把 CountsDetailed 五元组打包成 /status 的域分组建模。
func countsMapFrom(total, healthy, cooling, disabled, inFlightFull int) map[string]int {
	return map[string]int{
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
	}
}

// dynamicModelsCache 动态模型缓存。
var dynamicModelsCache struct {
	sync.RWMutex
	ids      []upstream.ModelInfo
	fetched  time.Time // 最近一次成功拉取时间
	lastFail time.Time // 最近一次拉取失败时间（负缓存）
}

const (
	// dynamicModelsTTL 模型目录缓存时长。曾是 1h；缩到 10min 对齐「面板实时、
	// API 缓存」的漂移痛点（PR #38 报告）：目录新增模型时面板立即可见，公开
	// /v1/models 最多滞后一个 TTL。再短就不值得——每次失效都是 2 次上游探测。
	dynamicModelsTTL        = 10 * time.Minute
	modelsFetchFailCooldown = 5 * time.Minute
)

// models 返回模型列表：纯动态（缓存 10min），失败/无号返回空列表（无静态兜底——
// 拉不出目录即意味着上游不可用，假名单只会让客户端选到 11102 的模型）。
func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	// 同步目录取当前令牌实际可见的子集，不改变共享的上游缓存。
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   h.modelList(tokenFrom(r)),
	})
}

// fmtCreditsPrefix 从上游 credits 原文提取倍率并格式化为 "[x0.05 credit]"。
// 上游格式不统一："x0.05 credits" / "x0.29" / "x0.00 credits" 等，
// 统一提取 x数字 部分，去 "credits" 后缀。
func fmtCreditsPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "credits")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "[" + s + " credit]"
}

// applyModelInfoFields 把上游模型对象全字段（ModelInfo）按「空值省略」写出规则
// 合入 /v1/models 条目：name/description/credits/tags/vendor/能力旗标/
// max_allowed_size/reasoning_effort/reasoning_summary。CN 动态分支与 global
// 探测命中分支共用（两域模型对象同构），保证输出字段集一致。
// 不覆盖 id/object/created/owned_by 及调用方先前写好的基础字段；上游未下发的
// 字段（零值）整体省略——不编造。
func applyModelInfoFields(entry map[string]any, mi upstream.ModelInfo) map[string]any {
	if mi.Name != "" {
		entry["name"] = mi.Name
	}
	if mi.Description != "" {
		// 积分倍率前缀：从 "x0.05 credits" / "x0.29" 等格式提取纯数字，
		// 统一为 "[x0.05 credit]" 前缀拼入 description，方便下游面板直接展示。
		if mi.Credits != "" {
			entry["description"] = fmtCreditsPrefix(mi.Credits) + " " + mi.Description
		} else {
			entry["description"] = mi.Description // descriptionZh 中文描述
		}
	}
	if mi.Credits != "" {
		entry["credits"] = mi.Credits // 积分倍率原文（如 "x0.05"），仅展示
	}
	if len(mi.Tags) > 0 {
		entry["tags"] = mi.Tags
	}
	if mi.Vendor != "" {
		entry["vendor"] = mi.Vendor
	}
	if mi.IsDefault {
		entry["is_default"] = true
	}
	if mi.SupportsImages {
		entry["supports_images"] = true // 多模态能力透出
	}
	if mi.SupportsReasoning {
		entry["supports_reasoning"] = true
		if mi.CanDisableThinking {
			entry["can_disable_thinking"] = true
		}
	}
	if mi.SupportsToolCall {
		entry["supports_tool_call"] = true
	}
	if mi.OnlyReasoning {
		entry["only_reasoning"] = true
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	if mi.ReasoningEffort != "" {
		entry["reasoning_effort"] = mi.ReasoningEffort
	}
	if mi.ReasoningSummary != "" {
		entry["reasoning_summary"] = mi.ReasoningSummary
	}
	return entry
}

// modelList 模型列表：CN 模型输出统一加 "cn:" 前缀（gateway 路由协议，与 resolveModel
// 对称）；global.enabled=true 时追加 global: 前缀的国际版名单。
// 纯动态：动态拉取失败/无号 → 该域空列表，无静态兜底。
func (h *Handler) modelList(tok *tokenstore.Token) []map[string]any {
	visible := func(realm, bare string) bool {
		return (tok == nil || tok.AllowsModel(realm+":"+bare)) && h.ModelVisible(realm, bare)
	}
	out := make([]map[string]any, 0)
	for _, mi := range h.fetchDynamicModels() {
		if !visible("cn", mi.ID) {
			continue
		}
		entry := map[string]any{
			"id":       "cn:" + mi.ID,
			"object":   "model",
			"created":  1753600000,
			"owned_by": "workbuddy",
		}
		// context_length / max_output_tokens 四级查找（upstream.model_catalog）：
		// 上游动态值（maxInputTokens/maxOutputTokens）权威 → 静态种子表 →
		// model.json 本地缓存 → models.dev 按需拉取（异步不阻塞本次响应，拉到后
		// 写 model.json 供下次命中）→ 1M 兜底 / max_output_tokens 省略。
		// 上游零值不再透出假 131072（误导 Codex/ZCode 等按 context_length 提前
		// 截断、白白丢上下文）。
		entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, h.cfg.Upstream.HTTP)
		if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, h.cfg.Upstream.HTTP); ok {
			entry["max_output_tokens"] = mo
		}
		// 上游模型对象全字段透出（name/描述/标签/倍率/能力旗标等，空值省略）。
		entry = applyModelInfoFields(entry, mi)
		// effort 能力透出——远端 supportedEfforts 权威，缺失落到 CN 静态兜底表
		// （客户端可发现档位，不再盲传）。无档位 → 省略字段。
		if efforts, def := upstream.EffortListing("cn", mi.ID, mi.Efforts, mi.DefaultEffort); efforts != nil {
			entry["reasoning_supported_efforts"] = efforts
			if def != "" {
				entry["reasoning_default_effort"] = def
			}
		}
		out = append(out, entry)
	}
	// global 模型名单：仅 GlobalEnabled=true 时列出（逃生门）。
	// 名单 = 纯动态探测结果（fetchGlobalModels，失败/无号 → 空）。
	if h.cfg.GlobalEnabled {
		// global 域 effort 能力三级查找：探测下发桶（权威）→ 静态兜底表 → 省略。
		// 先 fetchGlobalModels（内部探测并落 effort 桶），再按 id 取快照。
		globalIDs, globalAccount := h.fetchGlobalModels()
		// 探测对象形态的全字段条目（与 fetchGlobalModels 共享同一次探测缓存）：
		// 命中 id 才透出富字段；窄表/失败 → nil，按裸 ID 条目输出（不编造字段）。
		// globalAccount 为 nil（无 global 号）时返回 nil，跳过富字段映射。
		globalInfos := map[string]upstream.ModelInfo{}
		for _, mi := range h.cfg.Upstream.FetchGlobalModelInfos(globalAccount) {
			globalInfos[mi.ID] = mi
		}
		globalEfforts, globalDefaults := h.cfg.Upstream.GlobalEffortSnapshot()
		for _, id := range globalIDs {
			if !visible("global", id) {
				continue
			}
			entry := map[string]any{
				"id":       "global:" + id,
				"object":   "model",
				"created":  1753600000,
				"owned_by": "workbuddy",
			}
			// context_length / max_output_tokens 四级查找（与 CN 动态分支同口径）。
			var remoteCtx, remoteOut int64
			if mi, ok := globalInfos[id]; ok {
				entry = applyModelInfoFields(entry, mi)
				remoteCtx, remoteOut = mi.ContextWindow, mi.MaxTokens
			}
			entry["context_length"] = upstream.ContextWindowListingV4(id, remoteCtx, h.cfg.Upstream.HTTP)
			if mo, ok := upstream.MaxOutputTokensListingV4(id, remoteOut, h.cfg.Upstream.HTTP); ok {
				entry["max_output_tokens"] = mo
			}
			if efforts, def := upstream.EffortListing("global", id, globalEfforts[id], globalDefaults[id]); efforts != nil {
				entry["reasoning_supported_efforts"] = efforts
				if def != "" {
					entry["reasoning_default_effort"] = def
				}
			}
			out = append(out, entry)
		}
	}
	return out
}

// fetchGlobalModels 返回 global 模型名单（纯动态探测结果）及被探测账号。
// 缓存/失败回落封在 upstream.FetchGlobalModels（内部 1h + 5min 负缓存）。
// 本方法只负责"何时探测"：池中无 global 账号 → 空名单 + nil 账号（零上游调用）。
// 返回的 acct 供调用方在同一账号上取富 ModelInfo（FetchGlobalModelInfos 与
// FetchGlobalModels 共享缓存，不会触发第二次上游探测）。
// GlobalEnabled=false 时 modelList 已不进入本分支（逃生门在调用方 gate）。
func (h *Handler) fetchGlobalModels() ([]string, *auth.Auth) {
	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", "global")
	if acct == nil {
		return nil, nil
	}
	return h.cfg.Upstream.FetchGlobalModels(acct), acct
}

// fetchDynamicModels 从第一个可用 CN 账号拉模型列表（含 contextWindow/maxTokens），
// 缓存 10min。
// 选号与 /panel/api/models 完全同口径（AvailableUIDsForRealm("cn") 首个 + AuthByUID），
// 而非 Pool.Pick()：Pick 无 realm 过滤，混合池里可能选中 global 号去打 CN 端点，
// 表现为偶发失败/面板与 /v1/models 两套目录（PR #38 报告并给出的选号修复）。
// 缓存 + 5min 负缓存按既有语义**保留**（#38 原案整体删除缓存被拒）：公开端点逐请求
// 实时拉取 = 每次 2 个上游探测，客户端周期性刷新模型列表会持续打上游；上游故障时
// 无冷却窗口，客户端重试即放大请求量——负缓存正是为此设计（见 handler_test 吸收
// 上游 9832283 的注释）；且 cachedModelsSnapshot（gateway_hint 判定）依赖缓存写入。
func (h *Handler) fetchDynamicModels() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
		out := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return out
	}
	// 失败负缓存：冷却期内不再请求上游。
	if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
		dynamicModelsCache.RUnlock()
		return nil
	}
	dynamicModelsCache.RUnlock()

	uids := h.cfg.Pool.AvailableUIDsForRealm("cn")
	if len(uids) == 0 {
		return nil
	}
	acct := h.cfg.Pool.AuthByUID(uids[0])
	if acct == nil {
		return nil
	}
	infos, err := h.cfg.Upstream.FetchModels(acct)
	if err != nil || len(infos) == 0 {
		// 拉取失败只进负缓存（5min lastFail），不 NoteError：NoteError 喂的是 chat
		// 熔断器，models 端点偶发 5xx 跨界惩罚 chat 通道健康的账号；
		// models 拉取失败 ≠ 账号 chat 不可用。
		dynamicModelsCache.Lock()
		dynamicModelsCache.lastFail = time.Now()
		dynamicModelsCache.Unlock()
		return nil
	}
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = infos
	dynamicModelsCache.fetched = time.Now()
	dynamicModelsCache.lastFail = time.Time{} // 成功则清空负缓存
	dynamicModelsCache.Unlock()
	return infos
}

// cachedModelsSnapshot 只读模型目录缓存（TTL 内快照）；缓存冷/空 → nil。
// 不发起任何上游调用（hint 判定用：错误路径加一次 FetchModels 网络调用既拖慢
// 错误响应、又污染上游调用语义）。
func cachedModelsSnapshot() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if len(dynamicModelsCache.ids) == 0 || time.Since(dynamicModelsCache.fetched) >= dynamicModelsTTL {
		return nil
	}
	return dynamicModelsCache.ids
}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	// 客户端 IP 提取（按请求传递到 ChatStream，不透传时 upstream 侧忽略）；
	// 消除早年共享字段方案的并发交叉污染（issue：ClientIP 竞态）。
	clientIP := upstream.ExtractClientIP(r)
	// 请求体无大小上限（max_body_mb 已移除，对齐上游）：完整读入，超限类问题交由
	// 上游自然返回错误（其响应经既有错误分类链路透出，信息量更大）。#41 的截断
	// 防御语义保留在读错误路径——移除预拦截后，截断只可能来自客户端自己断流，
	// 读 body 出错就地 400，不把半截 JSON 喂上游 unmarshal 报 unexpected EOF 冤枉罚号。
	// 请求体上限（见 maxClientBodyBytes）：原来是无上限整读，单个超大 body 就能把
	// 进程内存打穿——中转站不能留这种 OOM 缺口。上限设得远高于任何正常请求。
	body, err := io.ReadAll(io.LimitReader(r.Body, maxClientBodyBytes+1))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "read body: "+err.Error())
		return
	}
	if int64(len(body)) > maxClientBodyBytes {
		writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large",
			fmt.Sprintf("request body exceeds %d MB limit", maxClientBodyBytes>>20))
		return
	}
	var peek struct {
		Stream bool   `json:"stream"`
		Model  string `json:"model"`
	}
	_ = json.Unmarshal(body, &peek)

	// 先处理明确屏蔽与临时避让，再选账号；旧客户端即使还缓存着模型 ID 也不会打上游。
	realmPlan, bareModel, excluded := h.modelPlan(peek.Model)
	if len(realmPlan) == 0 {
		traceError(r, excluded)
		switch excluded {
		case "model_offline":
			w.Header().Set("Retry-After", "30")
			writeOpenAIErrorHint(w, http.StatusServiceUnavailable, excluded,
				"model "+bareModel+" is temporarily offline at upstream; retry later or choose another model",
				"upstream reports this model is temporarily offline (11166); the model is skipped for a short while")
		case "model_not_allowed":
			writeOpenAIError(w, http.StatusBadRequest, excluded,
				"模型 "+peek.Model+" 对当前账号类型不可用（上游拒绝：model is not allowed for user type / "+
					"only available for authorized users）。它已从 /v1/models 移除；"+
					"如需使用请换模型，或升级账号类型后等待黑名单过期（1 小时）。")
		default:
			writeOpenAIError(w, http.StatusBadRequest, "model_unavailable",
				"模型 "+peek.Model+" 已被网关屏蔽，请从 /v1/models 选择其他模型。")
		}
		return
	}

	// 工具名名单：上游在没有 tools 的请求里会把工具调用吐成原生标记文本
	// （见 upstream/dsml.go），修复层用它做严格判定。名单来自「本请求声明的 tools」
	// 与「会话历史里出现过的工具名」两个来源——实测 tools 声明会在中转环节丢失，
	// 只认前者会让修复层在最需要它的场景下失效。
	// 在提示词/模型名改写之前取（那些改写不动 tools / messages[].tool_calls 子树）。
	declaredTools := upstream.ToolNameAllowlist(body)

	// realm 前缀解析（D6）：model 名可能带 "[realm:]" 前缀。剥出 realm + bareModel，
	// bareModel 用于选号/粘性/出站 body 重写（前缀是网关侧路由协议，上游只认裸名）。
	// 裸名 → ("cn", 原串)，CN 现状零回归。
	// 候选域序列（跨域路由）：cn:/global: 单域；auto: 按 pool.realm_priority 依次尝试
	// （默认 global→cn）；裸名维持历史的 cn 单域语义（零回归）。
	realm := realmPlan[0]
	// 令牌模型白名单：命中令牌且名单非空时，只放行名单内模型。
	// 放在选号之前——不白跑一次上游请求才被拒（那会白扣账号配额）。
	if tok := tokenFrom(r); tok != nil && !tok.AllowsModel(peek.Model) {
		traceError(r, "model_not_allowed")
		// 此时 st（请求统计）还没创建，直接回错即可：外层 responseObserver 会
		// 按实际状态码记进请求归档，不需要在这里动 st。
		writeOpenAIError(w, http.StatusForbidden, "model_not_allowed",
			"model "+peek.Model+" is not allowed for this API key")
		return
	}
	var modelRate string

	// 请求级统计：出口即打一行表格日志（任何路径都会走到）。
	// 已有 peek.Model，避免大上下文为日志再解析一次请求体。
	st := newChatStat(start, peek.Model, peek.Stream)
	if tr := requestTraceFrom(r); tr != nil {
		tr.stat = st
		st.requestID, st.start = tr.id, tr.start
		// 来源在 ServeHTTP 入口采集（此时才知道开关与请求头），此处转交给统计对象，
		// 让 stdout 流水行与归档事件共用同一份来源值，两处不会漂移。
		st.clientIP, st.userAgent = tr.clientIP, tr.userAgent
	}
	defer st.done()
	modelLabel := realm + ":" + bareModel
	if isAutoModel(peek.Model) {
		modelLabel = peek.Model
	}
	lease := h.cfg.RequestLog.StartModel(modelLabel, tokenFrom(r) == nil && h.loadLive().APIKey != "")
	defer lease.Release()
	canceled := func() bool {
		if r.Context().Err() == nil {
			return false
		}
		traceError(r, "client_canceled")
		st.status, st.outcome = 499, reqlog.OutcomeInterrupted
		w.WriteHeader(st.status)
		return true
	}

	tried := map[string]bool{}
	var lastErr error
	// modelBlock 记录本次是否因「模型级冷却」而选不到号（下方 acct==nil 分支填充）。
	// 默认零值 Blocked=false = 按既有的"没有可用账号"口径报错。
	var modelBlock pool.ModelBlockStatus

	// 会话粘性：从请求体提取会话键并解析绑定号（找不到/无效则 stickyUID 为空，走普通轮换）。
	// ExtractKey 与粘性开关解耦（issue #35 侧）：关闭粘性时会话头族的聚合主键仍按
	// 会话级（RequestIDForKey(sessKey)），不悄悄退化成轮级——提取本身与粘性无关。
	sessKey := session.ExtractKey(body)
	stickyUID := ""
	if h.cfg.Session != nil && sessKey != "" {
		// 按模型解析：绑定号在**当前模型**被 6004 限额时视为不可用 → 重新分配，
		// 而不是钉在限额号上反复失败（"限额后换不动号"的正解）。
		stickyModel := peek.Model
		if isAutoModel(peek.Model) {
			stickyModel = realm + ":" + bareModel
		}
		if uid, ok := h.cfg.Session.ResolveForModel(sessKey, stickyModel); ok {
			stickyUID = uid
		}
	}

	// 轮级聚合键：按 body 里最后一条 user 消息派生（同轮内所有上游调用同键，
	// 换 user 消息换键）。#170 起带会话键的客户端也统一走轮级（对齐官方桌面 CLI
	// 的 X-Conversation-Request-ID 轮级语义——TraceStartHook 每次 USER_PROMPT_SUBMIT
	// 清空重生成），故不再限 sessKey=="" 才计算；sessKey 由下方派生处以复合键方式
	// 入键（防不同会话同轮文本互撞）。
	// 必须在下方 prompt.Rewrite 之前取——改写会动 messages 内容，之后取会让键漂移。
	turnKey := session.TurnKey(body)

	// gateway_hint 判定所需的请求形态（image_url part）：在改写前取（与 turnKey
	// 同理）。11133「模型不支持图片」指向的前提。
	reqHasImage := hasImagePart(body)

	// 在途租约：成功选中即占名额；函数出口（含成功 return 与 panic）统一释放。
	var heldUID string
	defer func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
		}
	}()
	releaseHeld := func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
			heldUID = ""
		}
	}
	// unbindSticky 解绑当前会话粘性号（stickyUID 非空时）。仅在「账号对该模型真正不可用」
	// 与「realm 配置层矛盾」时调用。**在途占满/名额被抢不算不可用**——那是瞬时拥塞，
	// 解绑的代价是该会话 prompt cache 前缀全废，比多等几十毫秒贵得多。
	// 幂等：stickyUID 已空则空操作；不会误解绑其他轮的绑定。仅当 Session != nil 时 stickyUID 才会非空。
	unbindSticky := func() {
		if stickyUID != "" {
			h.cfg.Session.Unbind(sessKey)
			stickyUID = ""
		}
	}
	// bindOnSuccess 成功路径收敛会话绑定。
	//
	// 判据：**只有原绑定已被清除（账号永久失效 / 会话本来就没有绑定）才写入成功号**。
	// 原绑定仍在时，即使本单因临时故障（5xx / 429 / 超时 / 熔断 / 并发满载）借了别的号，
	// 也**不改绑**——临时故障会自愈，而改绑会作废该会话在上游的 prompt cache 前缀。
	// 永久失效（会话撤销 / 封禁 / 移除）由 dropStickyIfDisabled / unbindSticky 清掉 stickyUID，
	// 届时这里会把绑定落到实际成功的账号上。
	bindOnSuccess := func(a *auth.Auth) {
		if sessKey == "" || h.cfg.Session == nil || a == nil {
			return
		}
		if stickyUID != "" && a.UID != stickyUID {
			return // 原绑定仍在：本单借号，不改绑
		}
		h.cfg.Session.Bind(sessKey, a.UID)
	}
	// dropStickyIfDisabled 本单失败后被永久禁用（会话撤销 / 封禁 / 刷新失效）的
	// 恰好是粘性账号时立即解绑，让会话收敛到实际可用账号；临时故障不动绑定。
	dropStickyIfDisabled := func(uid string) {
		if stickyUID == "" || stickyUID != uid {
			return
		}
		if st, ok := h.cfg.Pool.Status(uid); ok && st.Disabled {
			unbindSticky()
		}
	}
	// fail 在轮转失败分支统一释放租约。**刻意不解绑会话粘性**。
	//
	// 为什么：8 个调用点里绝大多数是"请求侧问题"或"瞬时错误"——
	//   内容审核拦截 / prompt 超长 / 图片格式无效 / 参数或渠道无效 / 模型权限拒绝
	//   网络层抖动 / 上游 429 软限流 / token 刷新失败
	// 这些要么与账号无关（换个号必然同样的结果），要么是短时状态（下一步就恢复）。
	// 在失败处解绑会把这些瞬时事件升级成"这个会话换号"——代价是该会话在上游的
	// prompt cache 前缀全部作废、下一轮几十万 token 全量重算。
	//
	// 账号级真正不可用（冷却/熔断/禁用/6004 模型限额/积分保底/号已移除）不需要在这里
	// 处理：那些是持续状态，下一次请求进 ResolveForModel 时 validationSet 就不会包含它，
	// 粘性判据自然发现并改绑（PickByUIDForModelReason 也会给出对应 reason 触发解绑）。
	// 唯一必须立即解绑的是 realm 不符（配置层矛盾），在选号处单独处理。
	//
	// uid 参数保留是为了调用点可读性（失败的是哪个号）以及将来需要按号判定的场景。
	fail := func(uid string) {
		_ = uid
		releaseHeld()
	}
	// 速率只扣本跳的首帧等待，不能把整单此前的排队、退避和重试也扣掉。
	recordAttempt := func(uid string, delta pool.TokenUsageDelta, credit float64, hasCredit bool, started time.Time, ttfb time.Duration) {
		st.attempts++
		if delta.HasPromptTokens {
			st.promptTokens = delta.PromptTokens
		}
		if delta.HasCompletionTokens {
			st.completionTokens = delta.CompletionTokens
		}
		if delta.HasTotalTokens {
			st.totalTokens = delta.TotalTokens
		} else if delta.HasPromptTokens || delta.HasCompletionTokens {
			st.totalTokens = st.promptTokens + st.completionTokens
		}
		delta.Model = bareModel
		if delta.Model == "" {
			delta.Model = peek.Model
		}
		latency := time.Since(started)
		latencyMs := latency.Milliseconds()
		if latencyMs < 1 {
			latencyMs = 1
		}
		delta.HasLatencyMs = true
		delta.LatencyMs = latencyMs

		// HasCompletionTokens 是「本次有没有 token 观测」的独立判断，与速率怎么算
		// 无关，所以留在调用点；速率本身的边界（TTFB 缺失/超界）收在 tokensPerSecond。
		if delta.HasCompletionTokens {
			if tps, ok := tokensPerSecond(delta.CompletionTokens,
				time.Duration(latencyMs)*time.Millisecond, ttfb); ok {
				delta.HasTokensPerSecond = true
				delta.TokensPerSecond = tps
			}
		}
		h.cfg.Pool.RecordTokenUsage(uid, delta)

		// 用量时序记录。ok 以「上游是否给了 usage」判定：空 delta 意味着这次尝试
		// 没拿到任何 token 统计（传输错误 / >=400 / 解析失败），计为失败尝试。
		// 失败也计入请求数——否则重试放大在「用量」视图里看不见。
		if h.cfg.Usage != nil {
			realm := "cn"
			if a, ok := h.cfg.Pool.Status(uid); ok && a.Realm != "" {
				realm = a.Realm
			}
			h.cfg.Usage.Add(time.Now(), realm, uid, delta.Model, usage.Delta{
				PromptTokens:     delta.PromptTokens,
				HasPromptTokens:  delta.HasPromptTokens,
				CompletionTokens: delta.CompletionTokens,
				HasCompletion:    delta.HasCompletionTokens,
				TotalTokens:      delta.TotalTokens,
				HasTotal:         delta.HasTotalTokens,
				Credit:           credit,
				HasCredit:        hasCredit,
				HasCacheTokens:   st.hasCache,
				CacheHitTokens:   st.cacheHit,
				CacheMissTokens:  st.cacheMiss,
				ModelRate:        modelRate,
				LatencyMs:        delta.LatencyMs,
				HasLatency:       delta.HasLatencyMs,
				TokensPerSecond:  delta.TokensPerSecond,
				HasTPS:           delta.HasTokensPerSecond,
			}, delta.HasTotalTokens || delta.HasCompletionTokens || delta.HasPromptTokens)
		}
	}

	// 系统提示词改写（出站前、轮转前；每个请求一次）。
	//   - custom：用自有提示词替换客户端 system/developer（从源头消灭 system 指纹误报）。
	//   - append：开头连续 system/developer 块后插自有提示词，既有消息逐字不动
	//     （客户端项目规范/工具约定与网关提示词并用，issue #129）。
	//   - passthrough + 降级期：换 Degraded 中性提示词直达，不再先撞 400。
	//   - passthrough / append 非降级期：透传客户端原始 system（append 则再插一条网关 system）。
	// 降级裁决：append 在降级期退化为 replace（Rewrite(Degraded)）——append 带
	// 指纹原文重试是确定性再撞墙，replace 是一次性最小抢救（issue #129 设计 §4）。
	// L0 结构归位：首条必须是 system（上游渠道校验的硬要求——首条是 user 回
	// 11-128 "first message is not system prompt"，首条是 developer 回
	// "Illegal API invocation from an unapproved channel"，与内容拦截文案相同，
	// 极易误判）。custom/append 本来就以网关 system 开头，此步是 no-op。
	if h.repair.EnsureSystemFirst() {
		body = prompt.EnsureSystemFirst(body, prompt.Degraded)
	}

	// 段指纹：**客户端原始 system 文本**的 hash，在任何网关改写之前算。
	// 降级桶与记忆表都以它为 key——同一客户端无论当前是否被 append/replace，
	// 都落在同一个桶里，不会因为模式变化让历史记忆全部失配。
	seg := prompt.SystemDigest(body)

	// 局部降级检查：命中 (realm, seg) 桶时直达中性提示词，不再先撞一次 400。
	// 这是旧实现「整站到次日 00:00」的替代：只有带同一段的请求受影响。
	degraded := (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") &&
		h.degrade.Active(realm, seg)

	degradedApplied := false
	if h.cfg.PromptMode == "custom" && h.cfg.PromptText != "" {
		body = prompt.Rewrite(body, h.cfg.PromptText)
	} else if h.cfg.PromptMode == "append" && h.cfg.PromptText != "" && !degraded {
		body = prompt.Append(body, h.cfg.PromptText)
	} else if (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") && degraded {
		// append 在降级期退化为 replace：带指纹原文重试只会确定性再撞墙。
		body = prompt.Rewrite(body, prompt.Degraded)
		degradedApplied = true
	}

	// outbound model 名重写为 bareModel（D6）：realm 前缀是网关侧路由协议，
	// 上游不认前缀（global 账号也请求裸模型名）。裸名时 bareModel==peek.Model 恒等。
	if bareModel != peek.Model {
		body = rewriteModel(body, bareModel)
	}

	// 修复阶梯的请求级状态：base = 最终出站体的深拷贝（阶梯每级都从它派生，
	// 不在上一次结果上叠加——累积式变换互相污染，出问题极难定位）。
	rs := h.repair.NewStateWithSeg(body, realm, bareModel, seg)
	if degradedApplied {
		rs.MarkDegraded()
	} else if nb, lvl, ok := h.repair.Preapply(rs, realm); ok {
		// 段指纹记忆命中：这一段上次被某一级救回来过 → 首次出站就用该级形态，
		// 省掉一次必然的 400 往返（延迟与风控暴露都白付）。
		body = nb
		st.repairLevel = int(lvl)
		st.repairSeg = rs.Seg()
	}

	// 会话头族（issue #35）：后台按 X-Conversation-Request-ID（对话轮级）聚合请求，
	// 官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID。此处**轮转
	// 循环外**生成一次，循环内每次出站原样复用 → 换号/重试/降级全部同 ID，后台不再
	// 碎片化（此前网关一个都不发，上游按 HTTP 请求逐条记账，同一对话几十上百个
	// RequestID）。
	//   - conversationID：body 提取（透传客户端原值，缺省空串——不伪造）；
	//   - conversationRequestID：入站 X-Conversation-Request-ID 透传优先，否则按
	//     粘性 key 进程内稳定生成；粘性 key 也空时走轮级兜底（TurnKey/TurnRequestID），
	//     无 user 消息时退化成本请求级随机——轮转内捕获一次即共享；
	//   - messageID 在 ChatHeaders 内每条消息生成（消息级独立，无需外部可见）。
	// ConversationID passes the client dialog id through. Clients that have none
	// (Anthropic / Claude Code traffic) fall back to the session key, otherwise
	// the upstream prompt_cache_key degrades into one constant per account and
	// every client on that account ends up sharing a single, constantly evicted
	// prefix-cache slot.
	convID := session.ResolveConversationID(body)
	if convID == "" {
		convID = sessKey
	}
	chatMeta := upstream.ChatMeta{ConversationID: convID}
	if v := r.Header.Get("X-Conversation-Request-ID"); v != "" {
		chatMeta.ConversationRequestID = v
	} else if turnKey != "" && sessKey != "" {
		// 轮级复合键：sessKey 入键防跨会话同轮文本互撞（#170 统一轮级）。
		chatMeta.ConversationRequestID = session.TurnRequestID(sessKey + ":" + turnKey)
	} else if turnKey != "" {
		// 无会话键客户端：纯轮级键（既有兜底语义不变，存量会话键值零漂移）。
		chatMeta.ConversationRequestID = session.TurnRequestID(turnKey)
	} else if sessKey != "" {
		// 残留空态兜底（无 user 消息/无可签名内容）：会话级聚合，好于请求级随机。
		chatMeta.ConversationRequestID = session.RequestIDForKey(sessKey)
	} else {
		// 无会话键也无轮级键：请求级随机（轮转内捕获一次即共享）。
		chatMeta.ConversationRequestID = session.TurnRequestID("")
	}
	chatMeta.TraceID = r.Header.Get("X-Trace-ID")

	// 循环预算 = 换号次数 + 修复次数。阶梯的每次重发都要一次上游调用，若与
	// MaxRotate 共用预算，默认 3 次会在 L2/L3 就被吃光、永远走不到 L4。
	maxIter := h.cfg.MaxRotate + h.repair.Budget()
	if maxIter < h.cfg.MaxRotate {
		maxIter = h.cfg.MaxRotate
	}
	for i := 0; i < maxIter; i++ {
		if canceled() {
			return
		}
		// 选号：粘性号优先（PickByUIDForModel 已校验该模型可用性 + 在途未满），否则普通轮换。
		var acct *auth.Auth
		if stickyUID != "" && !tried[stickyUID] {
			// 在途占满时**原地退避重取同一个号**，而不是改绑。
			// 改绑的代价是该会话在上游的 prompt cache 前缀全部作废（几十万 token 重算）；
			// 等待的代价只是这一个请求多几十毫秒。会话粘性的价值全在"前缀不变"上，
			// 一遇并发就打散绑定等于把粘性关掉还多付一次换号。
			//
			// 但**本次请求内已经试过的号必须跳过**：否则该号持续失败（402/429/500）时
			// 每一轮轮转都会把它重新选回来，MaxRotate 耗尽后直接 503，明明池里还有好号。
			// 这是"粘性优先"与"失败要能换号"的分界：粘性管跨请求的稳定，tried 管本次内的推进。
			var reason string
			acct, reason = st.slots.sticky(r.Context(), h.cfg.Pool, stickyUID, bareModel)
			if acct == nil {
				// 只有「这个号对这个会话永久失去意义」才解绑：被移除 / 禁用 / 暂停选号。
				// 这三者都不随时间自愈，留着绑定只会每次请求白试一次。
				//
				// 冷却（账号级 until / 熔断 / 6004 模型限额）、积分保底、在途满**一律保留绑定**：
				// 它们都有到期时刻，到点自动恢复。目标是「一个会话钉死一个号」——为了一段
				// 可自愈的时间去改绑，换来的是上游 prompt cache 前缀整体作废。这一单临时借
				// 别的号完成，下一个请求还回原号。
				switch reason {
				case pool.StickyMiss, pool.StickyDisabled:
					unbindSticky()
				}
			} else if realm != "" && acct.Realm() != realm {
				// realm 不符是配置层矛盾（会话绑了跨域号），这类必须改绑。
				h.cfg.Pool.Release(acct.UID)
				unbindSticky()
				acct = nil
			}
		}
		var busy bool
		if acct == nil {
			acct, realm, busy = st.slots.take(r.Context(), h.cfg.Pool, tried, bareModel, realmPlan)
		}
		if acct == nil {
			if canceled() {
				return
			}
			if busy && lastErr == nil {
				// 真满载与模型冷却、上游 429、限额不足分开，避免建议用户重登或扩容。
				st.status, st.outcome = http.StatusTooManyRequests, reqlog.OutcomeHTTPError
				traceError(r, "pool_busy")
				w.Header().Set("Retry-After", "1")
				writeOpenAIError(w, st.status, "pool_busy", "all eligible accounts are at their concurrency limit; retry shortly")
				return
			}
			st.status = http.StatusServiceUnavailable
			// 记下"是不是模型级阻塞"。选号返回 nil 有两种完全不同的成因：
			//   (a) 池子真的没有可用号（账号级冷却/在途占满/积分保底）；
			//   (b) 号都在，但每个号都对这个模型处于模型级冷却（11102/6004）。
			// 两者此前都报 no_healthy_account，导致「模型不可用」被读成「号全挂了」。
			// 在这里取一次快照，供下方错误构造区分（issue #102 附带发现 1）。
			// 先按本次落点的 realm 判断（CN/global 同名模型互相独立）；本域查不到
			// 再退回全池口径保持旧行为。
			modelBlock = h.cfg.Pool.ModelBlockedRealm(realm, bareModel)
			if !modelBlock.Blocked {
				modelBlock = h.cfg.Pool.ModelBlocked(bareModel)
			}
			break
		}
		// 所有返回账号的路径都已占位；先登记租约，取消/异常出口同样只释放一次。
		heldUID = acct.UID
		if canceled() {
			return
		}
		st.uid = acct.UID
		// 同步昵称：请求流水行只写 uid8 时无法直观看是哪一号，昵称随本次选号带入日志行。
		st.nick = acct.Nickname
		tried[acct.UID] = true

		if h.cfg.Upstream != nil {
			modelRate = h.cfg.Upstream.ModelRate(realm, bareModel)
		}

		// token 临近过期 → 先 refresh（失败冷却换号）
		if acct.NeedsRefresh(h.cfg.RefreshSkew) {
			if err := h.cfg.Upstream.RefreshToken(acct); err != nil {
				lastErr = err
				var ue *upstream.Error
				switch {
				case errors.As(err, &ue) && ue.Kind == upstream.ErrSessionRevoked:
					h.cfg.Pool.Disable(acct.UID, "refresh session revoked: re-login required")
					dropStickyIfDisabled(acct.UID)
				case errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead:
					h.cfg.Pool.Disable(acct.UID, "refresh session dead")
					dropStickyIfDisabled(acct.UID)
				default:
					h.cfg.Pool.NoteError(acct.UID)
				}
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break // ctx 取消：终止轮转（refresh 失败换号退避）
				}
				continue
			}
			if err := acct.SaveAtomic(); err != nil {
				// 刷新成功但落盘失败：下次启动会用旧 token，必须暴露
				log.Printf("ERR: [server] chat refresh acct=%s: save auth failed: %v", logfmt.Label(acct.UID, acct.Nickname), err)
			}
		}

		// 客户端 IP 按请求传递（PassthroughIP 开启时注入；消除共享字段竞态）。
		attemptStarted := time.Now()
		hop := upstream.ChatTiming{OnSend: lease.Waiting}
		rc, status, respBody, terr := h.cfg.Upstream.ChatStreamTimed(r.Context(), acct, body, clientIP, chatMeta, &hop)
		if terr != nil || status >= 400 {
			st.observeHop(hop, time.Time{}, time.Now())
			lease.EndAttempt()
		}
		// 分类信封一次成型：upstream 已在错误路径返回 *upstream.Error（Kind +
		// Retry-After 头解析）。传输层错误（非 *Error）走抖动换号分支；防御分支
		// （terr 为 nil 但 status>=400，如 ErrNone 兜底）回落本地 Classify，双保险。
		var uerr *upstream.Error
		if errors.As(terr, &uerr) {
			status = uerr.Status
		}
		if uerr == nil && terr != nil {
			if r.Context().Err() != nil {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				canceled()
				return
			}
			// 上游超时 / 停滞：**不换号、不罚号**。
			//
			// 超时不是账号的问题：同一份请求换到别的号，撞上的是同一个慢上游，
			// 只会把客户端拖到 MaxRotate × header_timeout（部署值 600s 时最坏
			// 约半小时），期间还给一串健康号喂连败计数。此前全仓没有任何超时
			// 识别，超时和"网络抖动"共用同一条换号路径。
			//
			// 判定三态：net.Error.Timeout()（ResponseHeaderTimeout / Client.Timeout）、
			// 显式 deadline（DeadlineExceeded / os.ErrDeadlineExceeded）、以及
			// **客户端仍在但 ctx 被取消**——那只能是我们自己的空闲看门狗掐的流，
			// 也就是上游停滞。客户端主动取消已在上方独立处理，不罚账号。
			if isUpstreamTimeout(terr, r.Context().Err() != nil) {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				lastErr = fmt.Errorf("%w: %v", errUpstreamTimeout, terr)
				log.Printf("WARN: [server] upstream timeout acct=%s: %v (rotation stopped, account not penalized)",
					logfmt.Label(acct.UID, acct.Nickname), terr)
				break
			}
			// 网络层抖动：只换号，不喂熔断计数（传输层错误对连续失败连坐熔断过于严苛）。
			// 连败兜底（issue #114）：喂连败计数——连不上上游是「不知道原因的失败」，
			// 连败 N 次临时出池，单次/偶发不罚（NoteFailures 内部达阈才动作）。
			// 上游 client 已打 transport error 日志。
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = http.StatusServiceUnavailable
			lastErr = terr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（传输层错误换号退避）
			}
			continue
		}
		if status >= 400 {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = status
			var kind upstream.ErrKind
			if uerr != nil {
				kind = uerr.Kind
			} else {
				kind = upstream.Classify(status, string(respBody))
				uerr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody)}
			}
			// 内容拦截误报（passthrough/append 模式）：走**保真修复阶梯**，从轻到重：
			//   L2 拆句（断连续原文，一字不改、通道仍是 system）
			//   L3 搬家（system → 首条 user，一字不改）
			//   L4 局部降级（(realm,seg) 桶 + 短 TTL 换中性提示词）
			//
			// 每一级成功后写段指纹记忆：同一段第二次出现时直接从记忆级别起步，
			// 不再先撞一次 400（省一次往返，也省一次风控暴露）。
			// 全部用尽 → 记一次 realm 级失败（达到阈值触发 realm 全局兜底），
			// 并把这个请求交回内容防火墙分支（用户内容本身触发审核时确实无解）。
			// 内容问题非账号问题：applyErrorPolicy 不罚账号（见 ErrContentBlocked 分支）。
			if kind == upstream.ErrContentBlocked && (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") && !degradedApplied {
				if h.repair.Enabled() {
					if nb, lvl, ok := h.repair.Next(rs, realm); ok {
						body = nb
						delete(tried, acct.UID) // 单账号池也能拿到重试机会（阶梯占一次名额）
						releaseHeld()
						st.repairLevel = int(lvl)
						st.repairSeg = rs.Seg()
						if lvl == repairNeutral {
							h.degrade.Trigger(realm, rs.Seg())
							_, degradeUntil := h.degrade.Snapshot()
							log.Printf("WARN: [degrade] content-blocked -> scoped neutral prompt until %s (realm=%q seg=%s model=%q acct=%s attempt=%d)",
								degradeUntil.Format(time.RFC3339), realm, rs.Seg(), bareModel,
								logfmt.Label(acct.UID, acct.Nickname), i+1)
						} else {
							// 结构级修复是"一字不改"的，但仍必须留现场：改了什么、
							// 哪一段、哪个号，否则「模型行为微变」只能靠猜。
							log.Printf("WARN: [repair] content-blocked -> level=%s (realm=%q seg=%s model=%q acct=%s attempt=%d)",
								lvl, realm, rs.Seg(), bareModel,
								logfmt.Label(acct.UID, acct.Nickname), i+1)
						}
						continue
					}
					// 阶梯用尽：记 realm 级失败，跨过阈值就把整个 realm 兜底降级
					// （避免上游按 realm 封语义时，每个请求都白跑 4 次上游调用）。
					// 同时落一份现场（只含 system 文本与角色序列，不含用户内容）：
					// 这是"人工灌库"工作流的输入——离线二分定位触发段后写回记忆表。
					if path := h.repair.Dump(rs, realm, bareModel, "ladder_exhausted"); path != "" {
						log.Printf("WARN: [repair] ladder exhausted, dumped blocked request -> %s (realm=%q seg=%s model=%q)", path, realm, rs.Seg(), bareModel)
					}
					if h.degrade.NoteFailure(realm, rs.Seg()) {
						_, degradeUntil := h.degrade.Snapshot()
						log.Printf("WARN: [degrade] realm-wide fallback: %d+ distinct segments failed the whole repair ladder -> realm=%q degraded until %s",
							h.repair.cfg.FallbackThreshold, realm, degradeUntil.Format(time.RFC3339))
					}
				} else {
					// 逃生门（repair.enabled=false）：逐字保留旧行为——一次 400 即降级，
					// 换中性提示词同请求内重试一次。注意这里触发的是**全局桶**（seg 为空），
					// 与旧实现的进程级单例语义对齐。
					h.degrade.Trigger(realm, "")
					body = prompt.Rewrite(rs.base, prompt.Degraded)
					degradedApplied = true
					delete(tried, acct.UID)
					releaseHeld()
					_, degradeUntil := h.degrade.Snapshot()
					log.Printf("WARN: [degrade] content-blocked (likely system-prompt fingerprint false positive) -> serving degraded prompt until %s (realm=%q model=%q acct=%s attempt=%d)",
						degradeUntil.Format(time.RFC3339), realm, bareModel,
						logfmt.Label(acct.UID, acct.Nickname), i+1)
					continue
				}
			}
			if kind == upstream.ErrContentBlocked {
				traceError(r, "content_blocked")
				// 内容命中网关内容防火墙：立即回客户端，**不轮转**——换任何账号都会撞同一
				// 审核，轮转纯属浪费时间。不罚账号（ErrContentBlocked 分支无冷却/熔断/NoteError）。
				// error-passthrough：message 装上游 body 原文（code/msg/requestId 原样），
				// 不再改写成网关固定文案——客户端必须看到真实错误才能排查。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					// 空 body 兜底：无上游原文可透传，保留可读分类文案（不编造原文）。
					msg = "content blocked by upstream content firewall"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "content_blocked", msg,
					h.hintOf(upstream.ErrContentBlocked, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11115「prompt is too long」：立即透传上游原文回客户端，**不罚号不轮转**
			// ——上下文超限是请求的问题（同一 body 换任何号都超限，白扔健康号配额；
			// 与 WAF IP fail-fast 同哲学：确定与账号无关的错误直接终止轮转）。
			// applyErrorPolicy ErrPromptTooLong 分支零动作，fail 只释放租约。
			// message 装上游 body 原文（含真实 token 数与上限值——上游原文是最有价值
			// 的错误信息，客户端必须看到，禁止固定词覆盖）。
			if kind == upstream.ErrPromptTooLong {
				traceError(r, "prompt_too_long")
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				writeOpenAIErrorHint(w, http.StatusBadRequest, "prompt_too_long", promptTooLongMessage(string(respBody)),
					h.hintOf(upstream.ErrPromptTooLong, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 图片格式/数据无效：立即透传上游原文回客户端，不罚号不轮转。
			// 同一 body 换账号仍是同样的解析结果，轮转只会放大无效请求。
			if kind == upstream.ErrImageInvalid {
				traceError(r, "image_invalid")
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "image request was rejected by upstream"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "image_invalid", msg,
					h.hintOf(upstream.ErrImageInvalid, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 请求体解析失败（11101）：与 11115 / 图片无效同一哲学——同一 body 换任何
			// 账号都是同样的解析结果，轮转只会放大无效请求（每号一次上游调用 +
			// rotateBackoff 占用在途名额）。更要紧的是：继续轮转后末端会落到
			// 「其余保持 503」，把确定失败的请求伪装成"账号不可用、稍后再试"，
			// 客户端于是对必然失败的请求无限重试。立即透传上游原文回 400。
			if kind == upstream.ErrBadParams || kind == upstream.ErrChannelInvalid {
				// 渠道校验（11128 "conversation id missing"）与请求体解析失败同一哲学：
				// 头族是否齐全由**出站构造**决定，换账号不改变任何头——轮转必然重复失败，
				// 且会掩盖真实病因（用户看到"请求被拦截，请重新发送"，误以为是内容问题）。
				// 立即透传上游原文回 400，让渠道维度的失败可见。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				code := "bad_params"
				if strings.TrimSpace(msg) == "" {
					msg = "chat request body was rejected by upstream"
				}
				if kind == upstream.ErrChannelInvalid {
					code = "channel_invalid"
					if strings.TrimSpace(msg) == "" {
						msg = "chat request was rejected by upstream channel validation"
					}
				}
				traceError(r, code)
				writeOpenAIErrorHint(w, http.StatusBadRequest, code, msg,
					h.hintOf(kind, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 模型级权限拒绝（11158 / 11102 权限变体）：立即 400 终止轮转。
			// 与 11115 同一哲学——同类型账号**全部**没有该模型权限，换号只会把每个号
			// 都试一遍（实测 9 个号全试完 → 503 no_healthy_account，客户端误以为服务挂了）。
			// applyErrorPolicy 会把它拉进 modelDeny 黑名单，后续请求在入口就 400，
			// /v1/models 也不再列出。
			if kind == upstream.ErrModelNotAllowed {
				traceError(r, "model_not_allowed")
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "model is not allowed for current account type"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "model_not_allowed",
					"模型 "+bareModel+" 对当前账号类型不可用，已从 /v1/models 移除（上游："+clipRunes(msg, 240)+"）",
					h.hintOf(kind, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// lastErr 携带完整 body（uerr.Msg 在 upstream 侧截断 200 字符，透传语义
			// 要求原文全量）+ Kind/RetryAfter（末端映射与冷却时长共用）。
			if kind == upstream.ErrModelOffline {
				traceError(r, "model_offline")
				// 11166 模型暂时离线：与账号无关，立即终止轮转（换号无用），按模型维度
				// 短暂避让并透传上游原文。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "model " + bareModel + " is temporarily offline at upstream"
				}
				w.Header().Set("Retry-After", "30")
				writeOpenAIErrorHint(w, http.StatusServiceUnavailable, "model_offline", msg,
					h.hintOf(kind, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
			h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
			dropStickyIfDisabled(acct.UID)
			fail(acct.UID)
			// WAF IP 级 fail-fast（优先于 rotateBackoff 退避——IP 级拦截时退避无意义）：
			// 该次 WAF 403 喂入 IP 级状态机，若激活（短窗多号命中，IP 被拦而非账号）
			// 则立即终止轮转——继续换号只会把请求放大 MaxRotate 倍打同一出口 IP，
			// 加重风控。账号级软冷却已在上方 applyErrorPolicy 照常记账。
			if kind == upstream.ErrWafBlock && h.wafIP.noteWaf(acct.UID) {
				break
			}
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（分类错误换号退避）
			}
			continue
		}
		// 成功判定与粘性绑定一律**延后到这一跳真正成功之后**（见下方流式/非流式分支）：
		// 上游「200 已开流 + 一帧 error」是真实形态（6004 限流、内容拦截、审核），
		// 此前在读第一帧之前就 NoteSuccess + 清 11102 负缓存 + 绑粘性 → 被限流的号
		// 记成健康、粘性把会话钉死在它身上，后续每一轮都打同一个限流号。
		// 本次请求是被修复阶梯救回来的（L2/L3/L4）→ 记住「这一段在这级有效」，
		// 同一段的后续请求直接从该级起步，不必再先撞一次 400。
		defer rc.Close() // 只有成功取得响应体后才走到这里；失败/轮转不堆积 defer。
		if rs.Level() != repairNone {
			h.repair.Remember(rs, realm, rs.Level())
		}
		if peek.Stream {
			st.status = http.StatusOK
			stats := newChatStatsReaderSince(rc, attemptStarted)
			stats.lease = lease
			// gateway_hint（SSE）：成功状态 200 已开流，中途 error 帧透传时附加
			// hint 字段（hintFn 惰性求值——正常流零开销，只有真撞到 error 帧才
			// 组装请求上下文做判定）。
			// errFrame：上游 error 帧原文（观察者旁路采集），用于流尾的账号处置。
			var errFrame string
			// 标记修复：上游在没有 tools 的请求里会把工具调用吐成原生标记文本，
			// 这里在透传前还原成 delta.tool_calls（见 upstream/dsml.go）。
			// 第二个参数为 true = 名单为空时启用弱判定——tools 声明在链路上丢失是
			// 实测最常见的泄漏成因，只做严格判定等于对主场景不设防。
			repair := upstream.NewMarkupRepair(declaredTools, true)
			streamOut := &responseObserver{ResponseWriter: w}
			sErr := upstream.StreamHint(streamOut, stats, upstream.FrameHintFunc(func() upstream.HintContext {
				return h.hintContext(bareModel, reqHasImage)
			}), upstream.WithErrorFrameObserver(func(payload string) { errFrame = payload }),
				upstream.WithMarkupRepair(repair))
			var first time.Time
			if stats.seen {
				first = attemptStarted.Add(stats.TTFB())
			}
			st.observeHop(hop, first, time.Now())
			lease.EndAttempt()
			switch {
			case upstream.IsEmptyStreamError(sErr):
				// 上游 200 但空流（0 有效帧）：StreamHint 已写 error 帧 + [DONE]
				// 兜底（HTTP 头已发出只能 200），但这是上游缺陷不是成功——日志/
				// 状态收敛到 502 观测，与非流式 Aggregate 空流→502 upstream_parse
				// 同语义（此前 `_ =` 吞错把失败流记成 200，运维看到假成功）。
				// 只认 IsEmptyStreamError：客户端断连的写失败不误标（人已走，
				// 502 观测没有意义）。
				st.status = http.StatusBadGateway
				st.outcome = reqlog.OutcomeStreamError
				traceError(r, "upstream_parse")
				log.Printf("WARN: [server] stream acct=%s model=%s: empty upstream stream (200+0 frames)", logfmt.Label(acct.UID, acct.Nickname), bareModel)
			case errFrame != "":
				// 上游以 error 帧报错（6004 限流 / 内容拦截 / 审核）：按帧内容分类并
				// 处置账号——**不记成功、不清 11102 负缓存、不绑粘性**。此前这些动作
				// 在流开始前就做了，于是一个正在限流的号被当成健康号，粘性还会把
				// 整个会话钉在它身上，后续每轮都失败。
				kind := upstream.FrameKind(errFrame)
				traceError(r, kind.String())
				h.applyErrorPolicy(acct.UID, kind, errFrame, bareModel, nil)
				dropStickyIfDisabled(acct.UID)
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeStreamError
				log.Printf("WARN: [server] stream acct=%s model=%s: upstream error frame kind=%s payload=%s",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, kind, logfmt.Truncate(errFrame, 200))
			case sErr != nil && r.Context().Err() == nil && stats.readErr != nil:
				st.outcome = reqlog.OutcomeStreamError
				code := "upstream_stream_error"
				if isUpstreamTimeout(stats.readErr, false) {
					code = "upstream_stream_timeout"
				}
				traceError(r, code)
				// 未开流时仍可正确返回 502；开流后只发明确错误帧，不另写 HTTP 头。
				if streamOut.status == 0 {
					st.status = http.StatusBadGateway
					st.outcome = reqlog.OutcomeHTTPError
					writeOpenAIError(w, st.status, code, "upstream stream interrupted before first frame")
				} else {
					fmt.Fprintf(streamOut, "data: {\"error\":{\"code\":%q,\"message\":\"upstream stream interrupted\"}}\n\n", code)
					streamOut.Flush()
				}
			case sErr != nil && r.Context().Err() != nil:
				st.outcome = reqlog.OutcomeInterrupted
				traceError(r, "client_canceled")
			case sErr != nil:
				traceError(r, "client_interrupted")
				// 客户端写失败（断连）：上游帧无恙，账号健康——账号侧照常记成功
				// （与 default 同语义），请求日志归为 Interrupted（人已走，未完成）。
				st.outcome = reqlog.OutcomeInterrupted
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if sessKey != "" && h.cfg.Session != nil {
					bindOnSuccess(acct)
				}
			default:
				// 真成功：这一跳读完且上游没有报错，才记成功并让粘性跟上。
				st.outcome = reqlog.OutcomeSuccess
				h.cfg.Pool.NoteSuccess(acct.UID)
				// 令牌记账：本次请求的积分记到命中的令牌上（未命中令牌=全局 key，不记）。
				if tok := tokenFrom(r); tok != nil && h.cfg.Tokens != nil {
					if cr, okCr := stats.Credit(); okCr {
						h.cfg.Tokens.AddUsage(tok.ID, cr)
					} else {
						h.cfg.Tokens.AddUsage(tok.ID, 0)
					}
				}
				// 降级窗口已在内容拦截分支按 (realm, seg) 锁定（见 repairNeutral 的 Trigger），
				// 这里不再重复 Trigger：上游新语义是"拦截即锁 scoped 桶"，不需要等这次重试成功。
				// 11102 负缓存清命：该账号该模型实测成功，立即解除避让（不必等 TTL 到期）。
				// BlockModelClear 按 "11102" reason 前缀识别，只清 11102 条目、不碰 6004 独立冷却。
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				// 粘性跟随最终成功号：本轮成功的账号成为该会话的粘性绑定（覆盖旧绑定）。
				// 若 sticky 号失败、轮换到别的号成功，这里把会话重绑到新号，多轮对话下一跳不再随机抽。
				if sessKey != "" && h.cfg.Session != nil {
					bindOnSuccess(acct)
				}
			}
			credit, hasCredit := stats.Credit()
			if hit, miss, ok := stats.CacheTokens(); ok {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
			recordAttempt(acct.UID, stats.Usage(), credit, hasCredit, attemptStarted, stats.TTFB())
			// WARN 信号放 recordAttempt 之后：st.promptTokens 此时才是本次的观测值。
			if st.hasCache {
				cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss)
			}
			if n := repair.Converted(); n > 0 {
				// 修复命中：上游本来会把工具调用吐成正文标记，这里已还原成 tool_calls。
				// 打一行便于运维确认「这次不再空转」以及统计发生率。
				log.Printf("INFO: [server] stream acct=%s model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, n, len(declaredTools))
			} else if m := repair.Seen(); m > 0 {
				// 识别到标记却没还原：说明判定没过（工具名不合规 / 块内夹带正文 /
				// 参数畸形）。单独记一行，排障时能一眼区分「没识别到」与「识别到但拒绝」。
				log.Printf("WARN: [server] stream acct=%s model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
					logfmt.Label(acct.UID, acct.Nickname), bareModel, m, len(declaredTools))
			}
			// usage 缺失时保留 chatStat.toks 的 -1 哨兵（观测缺失 → 显示 "-"），
			// 不写入零值——否则「没观测到 usage」被伪造成「测得 0 token」，
			// 与非流式走 completionTokens 返回 -1 的口径不一致。
			if toks, hasUsage := stats.Tokens(); hasUsage {
				st.toks = toks
			}
			// 成本账本：末帧 usage 带 credit 与 token 总数时记录实测单价，
			// 供下次选号把免费/便宜的号排在前面。
			if hasCredit {
				st.credit = credit
				st.hasCredit = true
				if total, tok := stats.TotalTokens(); tok && total > 0 {
					h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
				}
			}
			return
		}
		var first time.Time
		resp, err := upstream.AggregateTimed(rc, func() { first = time.Now(); lease.FirstFrame() })
		st.observeHop(hop, first, time.Now())
		lease.EndAttempt()
		if err != nil {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			if canceled() {
				return
			}
			code := "upstream_parse"
			if isUpstreamTimeout(err, false) {
				code = "upstream_stream_timeout"
			}
			traceError(r, code)
			// 上游流解析失败：客户端还没看到任何输出，回 502 并告知原因。
			writeOpenAIError(w, http.StatusBadGateway, code, err.Error())
			st.status = http.StatusBadGateway
			st.outcome = reqlog.OutcomeHTTPError
			return
		}
		// 标记修复（非流式）：把正文里的原生工具调用标记还原成 message.tool_calls。
		// 只在「没有结构化 tool_calls」且「finish_reason 为 stop」时生效（见 dsml.go）；
		// 名单为空时走弱判定（tools 声明在中转环节丢失是常态）。
		mrepair := upstream.RepairAggregatedResponse(resp, declaredTools, true)
		if n := mrepair.Converted(); n > 0 {
			log.Printf("INFO: [server] non-stream model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
				bareModel, n, len(declaredTools))
		} else if m := mrepair.Seen(); m > 0 {
			log.Printf("WARN: [server] non-stream model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
				bareModel, m, len(declaredTools))
		}
		credit, total, hasCredit := usageCreditTotal(resp)
		if usage, ok := resp["usage"].(map[string]any); ok {
			if hit, okH := upstream.UsageCacheHitTokens(usage); okH {
				miss, _ := upstream.UsageCacheMissTokens(usage)
				st.cacheHit, st.cacheMiss, st.hasCache = int64(hit), int64(miss), true
			}
		}
		recordAttempt(acct.UID, usageDeltaFromResponse(resp), credit, hasCredit, attemptStarted, first.Sub(attemptStarted))
		if st.hasCache {
			cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss)
		}
		writeJSON(w, http.StatusOK, resp)
		st.status = http.StatusOK
		st.outcome = reqlog.OutcomeSuccess
		st.toks = completionTokens(resp)
		// 非流式同理：聚合成功（无 error 帧、非空流）才算这一跳成功，事后才记成功/绑粘性。
		h.cfg.Pool.NoteSuccess(acct.UID)
		// 令牌记账（非流式）：credit 来自聚合响应的 usage。
		if tok := tokenFrom(r); tok != nil && h.cfg.Tokens != nil {
			if hasCredit {
				h.cfg.Tokens.AddUsage(tok.ID, credit)
			} else {
				h.cfg.Tokens.AddUsage(tok.ID, 0)
			}
		}
		// 降级窗口已在内容拦截分支按 (realm, seg) 锁定（与流式分支同语义），此处不重复 Trigger。
		h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
		if sessKey != "" && h.cfg.Session != nil {
			bindOnSuccess(acct)
		}
		// 成本账本（非流式）：从聚合响应的 usage 取 credit 与 token 总数。
		if hasCredit {
			st.credit = credit
			st.hasCredit = true
			h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
		}
		return
	}
	// 末端错误透传（error-passthrough）：上游返回的错误原样透传，不再规范化成固定文案。
	// 上游返回（*upstream.Error）→ error.message 装**上游 body 原文**（code/msg/
	// requestId 原样保留）。HTTP 状态码按 OpenAI 兼容口径映射类别：ErrSoftRate → 429
	// （限流语义、客户端应等待重试），其余保持 503。本地调度类错误（无可用账号/
	// 传输层抖动/非上游返回的 lastErr）→ 保留自有文案 no_healthy_account（本地错误
	// 没有上游原文可透传，不编造）。
	status := http.StatusServiceUnavailable
	code := "no_healthy_account"
	msg := "all accounts are temporarily unavailable, please retry later"
	// 上游超时：轮转已在传输层分支止损（见 isUpstreamTimeout），这里给一条**能区分**
	// 的文案，别混进"没有可用账号"——两者的排查方向完全不同。
	if errors.Is(lastErr, errUpstreamTimeout) {
		code = "upstream_timeout"
		msg = "upstream timed out: rotation stopped (another account would hit the same slow upstream), please retry later"
	}
	// gateway_hint（末端透传）：上游错误按 Kind + 原文 + 请求形态判定；本地调度类
	// 错误（无上游原文）固定 no_healthy_account hint。
	hint := upstream.NoHealthyAccountHint()
	// upstreamMsgPassed 记录 error.message 是否已被上游原文占据：模型级阻塞分支
	// 据此决定要不要覆盖 msg（上游原文优先，含 requestId）。
	upstreamMsgPassed := false
	var ue *upstream.Error
	if errors.As(lastErr, &ue) {
		hint = h.hintOf(ue.Kind, ue.Msg, bareModel, reqHasImage, ue)
		switch ue.Kind {
		case upstream.ErrSoftRate:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
			msg = "rate limited: all accounts are cooling down, please wait a moment and try again"
		case upstream.ErrWafBlock:
			if h.wafIP.active() {
				// IP 级拦截措辞（fail-fast 终止路径）：网关出口 IP 被 WAF 拦截、
				// 轮转已止损、窗口过后自动解除。客户端提前重试无意义（换号不换 IP）；
				// 有上游原文时原文优先（下方统一）。
				code = "waf_ip_blocked"
				msg = "waf ip-level block: upstream firewall is blocking the gateway IP, rotation stopped; retry after the block window expires"
			}
		case upstream.ErrModelBlocked, upstream.ErrModelUnsupported:
			// 11102「该后端无此模型」：上游原文（下方统一透传）已经写清了原因，但
			// code 此前停在默认的 no_healthy_account —— 那是"服务端过载"的语义，
			// 客户端据此会不断重试（#81 里就是 503 → 客户端自动重试 5 次），而真正
			// 该做的是换个模型。用 400 + 明确的 code 把不可重试的性质讲清楚。
			code = "model_unavailable"
			status = http.StatusBadRequest
		}
		if s := strings.TrimSpace(ue.Msg); s != "" {
			// 上游原文优先：透传 code/msg/requestId，不拼接本地前缀。
			msg = s
			upstreamMsgPassed = true
		}
	}
	// 模型级阻塞覆盖上面的通用文案（放在最后 = 优先级最高）。
	//
	// 为什么能覆盖 code 而不丢信息：modelBlock.Reason 就是 BlockModelBackoff 存下的
	// 上游原因，已在 hint 里原样带出，所以覆盖 message 不会丢掉上游信息，反而补上
	// 了上游不会告诉客户端的两件事——「有几个号被挡」和「最早什么时候解封」。
	//
	// 用 400 而非 503：这是"你选的这个模型当前不可用"，不是"服务端暂时过载"。
	// 换号重试必然同样失败，客户端不该按可重试错误处理。
	if modelBlock.Blocked {
		code = "model_unavailable"
		// 有上游原文时保留它（含 requestId，用户要拿去向上游反馈），只把"有几个号
		// 被挡、最早何时解封"这类本地调度信息放进 gateway_hint。
		if !upstreamMsgPassed {
			msg = "model is unavailable on every account (per-model cooldown), try another model"
		}
		hint = fmt.Sprintf("model_blocked: %d account(s) cooling down this model", modelBlock.Count)
		if !modelBlock.Until.IsZero() {
			hint += "; earliest unblock at " + modelBlock.Until.Format(time.RFC3339)
		}
		if s := strings.TrimSpace(modelBlock.Reason); s != "" {
			hint += "; upstream: " + s
		}
		status = http.StatusBadRequest
	}
	// Retry-After 覆盖 429 与 503：
	//   429 —— 冷却剩余时间本地算得出来（上游重置墙钟 / Retry-After 头 / soft_rate 有界退避）。
	//   503 —— 号池全不可用（全号冷却/熔断/积分保底）。不告诉客户端就只能让它瞎撞，
	//          在"全池冷却"场景下等于把请求量放大数倍（中转站最常见的自伤方式）。
	// 400（model_unavailable 等）属确定性失败，不给 Retry-After——那会诱导无效重试。
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		if secs, ok := h.retryAfterSecs(ue, bareModel); ok {
			w.Header().Set("Retry-After", strconv.Itoa(secs))
		} else if status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", retryAfterSeconds(status))
		}
	}
	if canceled() {
		return
	}
	if code == "upstream_timeout" {
		hint = "upstream did not respond in time; no account was penalized"
	}
	traceError(r, code)
	writeOpenAIErrorHint(w, status, code, msg, hint)
	st.status = status
	st.outcome = reqlog.OutcomeHTTPError
}

// retryAfterSeconds 返回给客户端建议的重试等待秒数。
//
// 取值依据：503 基本都是"号池暂时没有可用号"，池内软冷却是个位数量级，
// 5s 足够避免重试风暴又不至于让用户等太久；429 是限流/配额，需要更长退避。
func retryAfterSeconds(status int) string {
	if status == http.StatusTooManyRequests {
		return "30"
	}
	return "5"
}

// tokensPerSecond 计算吐字速率（token/s），返回 (速率, 是否有意义)。
//
// 分母用「生成耗时」= 端到端耗时 - 首 token 等待（TTFB），不是端到端耗时。
//
// 为什么要减：不减的话，首 token 等待越长、报告速率被压得越低。同一模型换个
// 上游或网络，TTFB 从 0.3s 涨到 2s，速率能凭空掉一半——读起来像"模型变慢了"，
// 其实只是排队久了。issue #34 报的正是这个，维护者也确认「速率计算时并没有减去
// 首token到达时间」。
//
// ttfb<=0 表示没有观测。非流式聚合也以实际读到的首个上游 data 帧为准。
// 没测到时不猜、不扣——凭空假定一个 TTFB 会把分母推向零、把速率抬成虚高，
// 比不扣更糟。只有真测到才扣。
//
// 同理，ttfb 不小于总耗时时（时钟粒度、或 TTFB 落在计时终点之后）退回端到端耗时，
// 避免零/负分母。token 数为负哨兵值（-1 = 观测缺失）时返回 false。
//
// 扣除后不足 minGenWindow 也退回端到端（issue #127）：ttfb 量的是「首个 SSE 帧
// 到达」，当上游把整个响应攒到最后一次性下发（假流式/中间层攒批刷新——首帧与
// 末帧几乎同时到）时，total−ttfb 只剩几毫秒，拿它当分母会把几百 token 除成
// 上万 tok/s 的幻数。这种形态下「生成时长」根本不可测，诚实的分母只有端到端。
//
// 用量账本（handler）与控制台流水行（logging.go）都走这一个函数：两处各算一遍时
// 口径漂移过一次（流水行漏扣 TTFB、与面板数字对不上），共用是防再次分叉的唯一办法。
func tokensPerSecond(completionTokens int64, total, ttfb time.Duration) (float64, bool) {
	if completionTokens < 0 || total <= 0 {
		return 0, false
	}
	gen := total
	if ttfb > 0 {
		if g := total - ttfb; g >= minGenWindow {
			gen = g
		}
	}
	return float64(completionTokens) / gen.Seconds(), true
}

// minGenWindow 可信生成窗口的下限：扣除 TTFB 后剩余窗口不足该值即视为「生成
// 时长不可测」，退回端到端耗时（见 tokensPerSecond 注释，issue #127）。
// 真流式下首帧到末帧通常铺满剩余窗口，200ms 远低于正常生成时长，不影响真实
// 快速输出（如缓存命中后的爆发）被如实报告。
const minGenWindow = 200 * time.Millisecond

// promptTooLongMessage 11115 透传 message：上游 body 原文（含真实 token 数/
// 上限值/requestId，客户端自行排查）；空 body 兜底为可读分类短文案（不编造原文）。
func promptTooLongMessage(body string) string {
	if strings.TrimSpace(body) == "" {
		return "prompt is too long"
	}
	return body
}

// usageCreditTotal 从聚合响应取 usage.credit 与 total_tokens（成本台账非流式入口）。
// 任一字段缺失/非法 → ok=false（不记录）。
func usageCreditTotal(resp map[string]any) (credit float64, total int, ok bool) {
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return 0, 0, false
	}
	c, _ := usage["credit"].(float64)
	t, _ := usage["total_tokens"].(float64)
	if t <= 0 {
		return 0, 0, false
	}
	return c, int(t), true
}

// rotateBackoff 轮转间指数退避 + 抖动（WAF 403 修复 P0-2）：第 i 次轮转失败
// （continue 换号前）等待 backoffAfter(i)（500ms·2^i 封顶 8s，±25% 抖动），
// ctx 取消（客户端断连/优雅停机）返回 false——调用方立即终止轮转（客户端已走，
// 换号重试无意义）。退避是「换号前歇一下」让上游频控窗口滑过；正常单号请求
// （首次成功）不经过本函数，零开销。
func rotateBackoff(i int, ctx context.Context) bool {
	d := backoffAfter(i)
	if d <= 0 {
		return ctx.Err() == nil
	}
	if !sleepCtx(ctx, d) {
		log.Printf("WARN: [server] rotate backoff aborted: ctx cancelled")
		return false
	}
	return true
}

// errUpstreamTimeout 上游超时的哨兵：末端出口据此给出与「没号可用」可区分的文案。
var errUpstreamTimeout = errors.New("upstream timeout")

// isUpstreamTimeout 判断这一跳的失败是否属于「上游超时 / 停滞」。超时不是账号的
// 问题，换号注定白换（同一份请求撞同一个慢上游），必须止损：不轮转、不罚号。
// 三态判定见传输层错误分支的注释。
func isUpstreamTimeout(err error, clientGone bool) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	return !clientGone && errors.Is(err, context.Canceled)
}

// applyErrorPolicy 按错误分类对账号施加冷却/禁用/熔断策略（最终版状态机）。
// kind 是唯一权威分类（来自 upstream.Classify / ChatStreamContext 的 *Error 信封），
// 此处不再按原始 status 二次判断。仅在 chatCompletions 轮转循环内调用：内容拦截
// 会立即 400 返回，其余种类 continue 换号（continue 前由 rotateBackoff 退避）。
//
// 十条路径，各司其职：
//   - ErrHardCredit → CooldownUntilTomorrow4AM：即时硬冷却到次日 04:00（等签到恢复）。
//   - ErrSoftRate → 优先对齐上游重置墙钟（带「将在 … 重置」时 6004 走模型级豁免、
//     非 6004 走账号级，均不指数堆加）；无重置时间才走有界退避。冷却时长优先采信
//     Retry-After 头（uerr.RetryAfter，body 文案墙钟之外的头形态来源）。
//   - ErrWafBlock → 账号级软冷却：**不 Disable**——WAF 403 是 IP/指纹维频控信号，
//     罚过即走、到期自愈。时长优先 Retry-After 头；缺失按 wafCooldownBase(60s)
//     起 · softStreak 指数、封顶 soft_rate_max 的既有 CooldownSoftRate 有界退避。
//     基数经 jitterDur 抖动（防多账号同相位冷却到期再聚团）。
//   - ErrNotFound → Cooldown(CoolSoft, notFoundCooldown 固定 60s)：短冷却防雪崩。
//   - ErrSessionDead → Disable：session 死亡，永久禁用（需人工重登）。
//   - ErrContentBlocked → 不罚账号；passthrough 首遇触发降级重试，最终仍拦则回 400。
//   - ErrBadParams → 不罚账号，且与 ErrPromptTooLong/ErrImageInvalid 同待遇：
//     调用方在轮转循环内即刻 400 透传原文终止（换号必然同样失败）。
//   - ErrPromptTooLong → 11115：请求的问题不是账号的问题。零动作（不冷却/不熔断/
//     不 NoteError、不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrImageInvalid → 图片格式/数据无效：请求的问题不是账号的问题（同一 body
//     换任何号都会得到相同的解析错误）。零动作（不冷却/不熔断/不 NoteError、
//     不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrModelBlocked → BlockModelBackoff：(账号, 模型) 11102 负缓存避让。
//   - ErrServer → NoteError：喂单一连续失败计数器 fails + 累计错误 errTotal，
//     达到 breakerThreshold 触发熔断（指数退避）。
//   - 其他（default：ErrClient/ErrNone）→ 只换号不罚（防雪崩），不喂熔断；ErrClient
//     额外喂连败计数（NoteFailures，issue #114）：未知 4xx 连败 N 次临时出池。
//
// body 仅在 ErrSoftRate/ErrAccountFault 分支用于解析重置时间/分野；model 为请求
// 携带的模型名。uerr 是 ChatStreamContext 返回的分类信封（可携带 RetryAfter）；
// 零值/防御路径下为 nil，冷却时长回落既有计算。
func (h *Handler) applyErrorPolicy(uid string, kind upstream.ErrKind, body, model string, uerr *upstream.Error) {
	switch kind {
	case upstream.ErrHardCredit:
		// 402 + 余额关键词即积分耗尽：同步冷却到次日 04:00（签到任务 09/21 点恢复），
		// 不需要异步核查（冗余）。立即换号。
		h.cfg.Pool.CooldownUntilTomorrow4AM(uid, "余额不足")
	case upstream.ErrSoftRate:
		// 统一对齐上游重置时间：只要 body 带「将在 … 重置」，无论业务 code 是
		// 6004 还是 11140 rate-limiting 等形态，都精确冷却到该墙钟、绝不指数堆加。
		//   - 模型级（6004）→ CooldownSoftForModel：写 modelCooldowns[model]，切模型豁免。
		//   - 账号级（非 6004）→ CooldownSoftRate：写账号级 until，不产生模型豁免。
		modelRateLimited := upstream.IsModelRateLimit(body)
		if resetAt, ok := upstream.ParseRateReset(body); ok {
			if modelRateLimited {
				h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), resetAt, model, "6004 model rate limit")
				return
			}
			h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), resetAt, "429 rate limit")
			return
		}
		// body 无重置文案但带 Retry-After 头 → 冷却到该时刻（不做指数堆加）。
		// 头优先于「有界退避」，但低于 body 重置文案（文案是上游更权威的口径）。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), time.Now().Add(uerr.RetryAfter), "429 rate limit (retry-after)")
			if modelRateLimited {
				h.cfg.Pool.RecordModelRateLimitAudit(uid, model, "6004 model rate limit (reset unknown)")
			}
			return
		}
		// 无重置时间 → 账号级有界退避（soft_rate 基数起、softStreak 翻倍、封顶
		// soft_rate_max；已在冷却中的兜底探测不翻倍）。基数取 h.softCooldown()
		// （热改优先），管理面板改 soft_rate 后立即生效。
		h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), time.Time{}, "429 rate limit")
		if modelRateLimited {
			h.cfg.Pool.RecordModelRateLimitAudit(uid, model, "6004 model rate limit (reset unknown)")
		}
	case upstream.ErrWafBlock:
		// WAF 403（无业务信封拦截形态）。软冷却复用 CooldownSoftRate 家族：基数
		// wafCooldownBase（60s，抖动后落 [45s,75s]）、softStreak 指数升级、封顶
		// soft_rate_max、冷却中兜底探测不翻倍——全部继承既有语义。
		// Retry-After 头优先（WAF 拦截页可能带该头）。不 Disable。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Now().Add(uerr.RetryAfter), "waf 403 block (retry-after)")
			return
		}
		h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "waf 403 block")
	case upstream.ErrSessionDead:
		h.cfg.Pool.Disable(uid, "12153 session dead")
	case upstream.ErrSessionRevoked:
		// 上游明确撤销登录会话（401 + WWW-Authenticate "Session has been revoked"）：
		// 不依赖本地到期时间，直接标记为需重新登录；同 UID 重新登录后会热加载恢复。
		h.cfg.Pool.Disable(uid, "session revoked: re-login required")
	case upstream.ErrModelOffline:
		// 11166：模型暂时离线，与账号无关。按域记短 TTL 避让 + 账号级模型退避，
		// 不冷却账号、不喂熔断计数。
		realm := ""
		if a := h.cfg.Pool.AuthByUID(uid); a != nil {
			realm = a.Realm()
		}
		if h.modelOffline != nil && realm != "" {
			h.modelOffline.Deny(realm, model)
		}
		h.cfg.Pool.BlockModelBackoff(uid, model, "11166 model offline")
	case upstream.ErrNotFound:
		// 404 短冷却（软冷却），防雪崩。固定 notFoundCooldown，不随 soft_rate 退避：
		// 偶发路径缺失不是限流信号，不该按限流惩罚升级。
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, notFoundCooldown, "upstream 404")
	case upstream.ErrAccountFault:
		// 账号级授权/配额故障按 msg 分野（口径与 Classify 的 accountFaultMarkers 一致）：
		//   - "request illegal"（code 11140）→ 账号级**授权封禁**：硬禁用（Disable）。
		//   - 14017（trial not activated）→ register 未完成，补完 register 后可能自愈，
		//     **保持软冷却**（禁用会让用户补完 register 后仍无法用）。
		// 大小写不敏感（与 Classify 的 marker 匹配同口径）。
		if strings.Contains(strings.ToLower(body), "request illegal") {
			// 第二道护栏：渠道校验家族的业务码**永远不是** 11140 账号封禁——同码不同因，
			// 封禁码是 11140。没有这条时，一次渠道校验变体就能把好号打进「已禁用（需重新
			// 登录）」：面板显示需要重扫，而凭证从来没问题（2026-10 现场，见 client.go
			// IsChannelCheck 注释）。第一道在 Classify，这里兜将来分类路径变化的底。
			if upstream.HasChannelCheckCode(body) {
				h.cfg.Pool.Cooldown(uid, pool.CoolSoft, h.softCooldown(), "channel check (not a ban)")
				return
			}
			h.cfg.Pool.Disable(uid, "account banned by upstream (11140 request illegal), re-login required")
			return
		}
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, h.softCooldown(), "account fault (14017)")
	case upstream.ErrServer:
		// 5xx 上游故障：Classify 已把 ≥500 判为 ErrServer，在此喂熔断计数（不再手写 status>=500）。
		h.cfg.Pool.NoteError(uid)
	case upstream.ErrContentBlocked:
		// 内容策略拦截（误报）：内容问题非账号问题，不罚账号（无冷却/熔断/NoteError）。
		// passthrough 模式由 chatCompletions 内降级重试处理；custom 模式本不会到此分支。
	case upstream.ErrPromptTooLong:
		// 11115「prompt is too long」：请求的问题不是账号的问题（同一 body 换任何
		// 号都超限）。零动作（不冷却/不熔断/不 NoteError，同 ErrContentBlocked 待遇），
		// chatCompletions 已直接透传原文返回不轮转——该分支只为文档完备。
	case upstream.ErrImageInvalid:
		// 图片格式/数据无效：请求的问题不是账号的问题（同一 body 换任何号都会
		// 得到相同解析错误）。零动作，chatCompletions 已 fail-fast 透传。
	case upstream.ErrChannelInvalid:
		// 渠道校验拦截（400 + 11128 "conversation id missing"）：出站头族不齐（缺
		// X-Conversation-* 三件套任一项）。头是网关构造的，换账号不改变任何头——
		// 零动作（不冷却/不熔断/不 NoteError，同 ErrContentBlocked 待遇）；
		// chatCompletions 已 fail-fast 400 透传原文、终止轮转。
		// 修好 injectConversationHeaders 后本分支应不再触发（保留作可观测兜底：
		// 若真机仍命中，说明渠道校验还要求别的头，届时按 400 原文排查）。
	case upstream.ErrBadParams:
		// 请求体解析失败（400 + Unmarshal chat params failed / 11101）：发给上游的 body
		// 有问题（网关侧不再截断，均为客户端畸形 JSON）。换了账号照样 400，
		// 不罚账号（无冷却/熔断/NoteError，同 ErrContentBlocked 待遇）；chatCompletions
		// 已 fail-fast 400 透传原文、终止轮转——「换号可能有不同模型权限」属 11102
		// （ErrModelBlocked）的分类域，与本类无关。
	case upstream.ErrModelBlocked:
		// 11102「该后端无此模型」：(账号, 模型) 负缓存避让。复用 modelCooldowns 机制
		// （与 6004 同域），选号侧 healthyForModel 对该账号自动避开该模型。
		// 立即换号（本轮 continue），该账号该模型冷却，下次选号避开。
		h.cfg.Pool.BlockModelBackoff(uid, model, upstream.ModelBlockReason)
	case upstream.ErrModelUnsupported:
		// 11103「Backend [x] is not supported」：模型后端配置不支持（如图片/视频等非 chat
		// 模型被当 chat 调用）。模型级问题，不罚账号；同样按 (账号, 模型) 负缓存避让，
		// 该域所有账号都命中后 /v1/models 自动隐藏该模型（ModelBlockedRealm）。
		h.cfg.Pool.BlockModelBackoff(uid, model, "11103 model backend unsupported")
	case upstream.ErrModelNotAllowed:
		// 11158「模型对当前账号类型不可用」：账号本身没问题（码是好的、额度也在），
		// 换号没有意义——同类型账号全都没有这个模型的权限。所以：
		//   1) 拉进进程内黑名单（/v1/models 立即不再列出，后续请求入口直接 400）；
		//   2) 仍然给当前 (账号,模型) 打一个负缓存，避免本轮继续撞；
		//   3) 不 NoteError / 不冷却该账号。
		if h.modelDeny != nil {
			// 黑名单按域隔离：CN 的权限结论不外推到 global 同名模型。
			realm := ""
			if a := h.cfg.Pool.AuthByUID(uid); a != nil {
				realm = a.Realm()
			}
			if realm != "" {
				h.modelDeny.Deny(realm, model)
			}
		}
		h.cfg.Pool.BlockModelBackoff(uid, model, "11158 model not allowed for user type")
	default:
		// 其余（ErrClient/ErrNone）：只换号不罚（防雪崩），不喂熔断。
		// ErrClient（未知 4xx）喂连败计数（issue #114）：连续 N 次该形态失败 →
		// 账号临时出池（NoteFailures 达阈降权），单次/偶发不罚（不误伤）。ErrNone
		// 到这里属防御路径（status>=400 但分类成功），语义不明不喂。
		if kind == upstream.ErrClient {
			h.cfg.Pool.NoteFailures(uid)
		}
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeOpenAIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "api_error",
			"code":    code,
		},
	})
}

// retryAfterSecs 计算下游 429 响应的 Retry-After 秒数（向上取整到秒）。
// 两个来源，取较晚者——两者都是「至少等这么久」：
//   - 池内最早可服务时刻（Pool.EarliestServableIn）：账号冷却/熔断/连败降权/模型级
//     6004·11102 冷却的真实截止，回答"重试多久之后真能成功"；
//   - 上游明示的等待时长（uerr.RetryAfter）：本次失败那一跳的上游建议。
//
// 算不出来就返回 ok=false，调用方不带该头（不编造）：例如这次只是因为 MaxRotate
// 用完而池内其实还有健康号（等待值=0），此时让客户端立刻重试才对，报一个数字反而
// 把它拦在门外。
func (h *Handler) retryAfterSecs(ue *upstream.Error, model string) (int, bool) {
	wait, ok := h.cfg.Pool.EarliestServableIn(model, time.Now())
	if ue != nil && ue.RetryAfter > wait {
		wait, ok = ue.RetryAfter, true
	}
	if !ok || wait <= 0 {
		return 0, false
	}
	return int((wait + time.Second - 1) / time.Second), true
}

// wafCooldownBase WAF 403 软冷却基数（建议 60s 起；抖动 ±25% 后落 [45s,75s]，
// 实际进入 CooldownSoftRate 后再按 softStreak 指数、封顶 soft_rate_max）。
// 与 SoftCooldown 分流的原因：WAF 403 是 IP/指纹维频控，信号比 429「账号级限流」轻
// （账号本身健康），但比 404 重（带粘性会连环）；60s 级的快速避让已足够让频控窗口
// 滑过。抖动复用 backoff.go jitterDur（单一来源）。
const wafCooldownBase = 60 * time.Second

// writeOpenAIErrorHint 同 writeOpenAIError，另在 error 对象上附加
// error.gateway_hint（hint 为空串时不带字段——未覆盖形态不编造）。
// message 仍是上游原文透传（hint 只做并列补充，绝不替换/包装 message）。
func writeOpenAIErrorHint(w http.ResponseWriter, status int, code, msg, hint string) {
	if hint == "" {
		writeOpenAIError(w, status, code, msg)
		return
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message":      msg,
			"type":         "api_error",
			"code":         code,
			"gateway_hint": hint,
		},
	})
}

// hasImagePart 报告聊天请求体是否携带多模态 image_url part（OpenAI 兼容形态
// messages[].content[] {type:"image_url"}）。畸形/其他形态一律 false（hint 侧
// 宁缺勿滥：判不出带图就不给「模型不支持图片」指向）。
func hasImagePart(body []byte) bool {
	var peek struct {
		Messages []struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &peek) != nil {
		return false
	}
	for _, m := range peek.Messages {
		for _, p := range m.Content {
			if p.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

// hintContext 组装 chatCompletions 的 gateway_hint 判定上下文：请求裸模型名 +
// 是否带图 + 模型目录 supports_images 声明（目录未收录 → ModelInCatalog=false，
// 不做「不支持」判定，防查不到误判）。仅错误路径调用（成功请求零开销）。
//
// 目录查询只读既有缓存快照（cachedModelsSnapshot），**不触发上游拉取**：错误路径
// 加一次 FetchModels 网络调用既拖慢错误响应、又污染上游调用语义（错误风暴时放大
// 请求量——与 WAF IP fail-fast 的「不放大请求量」哲学相悖）。缓存冷（最近 10min 未
// 拉过）→ ModelInCatalog=false，11133 退中性 hint（宁缺勿滥，不编造能力事实）。
func (h *Handler) hintContext(bareModel string, hasImage bool) upstream.HintContext {
	ctx := upstream.HintContext{Model: bareModel, HasImage: hasImage}
	if bareModel == "" {
		return ctx
	}
	for _, mi := range cachedModelsSnapshot() {
		if mi.ID == bareModel {
			ctx.ModelInCatalog = true
			ctx.ModelSupportsImages = mi.SupportsImages
			return ctx
		}
	}
	return ctx
}

// hintOf 末端错误透传的统一 hint 入口：kind + 上游原文 + 请求上下文 →
// gateway_hint 文案（upstream.GatewayHint 单一事实来源）。uerr 为 nil 时回落
// body 原文判定（防御路径）。transport 层错误（lastErr 非 *upstream.Error 且
// 上游没回 body）→ 无 hint（不编造）。
func (h *Handler) hintOf(kind upstream.ErrKind, body, bareModel string, hasImage bool, uerr *upstream.Error) string {
	msg := body
	if uerr != nil && uerr.Msg != "" {
		msg = uerr.Msg
	}
	return upstream.GatewayHint(kind, msg, h.hintContext(bareModel, hasImage))
}

// rateLimitReason 把限流错误翻译成 (code, message)，两类原因分开报——
// 客户端据此决定是"降速重试"还是"减少并发"。
func rateLimitReason(err error) (string, string) {
	if errors.Is(err, tokenstore.ErrConcurrencyExceeded) {
		return "token_concurrency_limited", "this API key has reached its concurrency limit"
	}
	return "token_rate_limited", "this API key has exceeded its requests-per-minute limit"
}

// clipRunes 按 rune 截断（避免把多字节字符截成半个），超出加省略号。
// 用于把上游原文塞进给客户端看的短消息里——完整原文仍在 message 字段外的日志中。
func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
