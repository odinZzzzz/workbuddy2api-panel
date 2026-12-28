# qqbot-rs — Rust 底层与工具 sidecar

**定位：补充，不替换。** Go 侧 `qqbot/`（8090 主链路）、Cordis（8091 插件引擎）、NapCat OneBot（8092）
全部原样保留、零改动、不回滚。这个 crate 另起一个独立进程，默认监听 `127.0.0.1:8093`，
把 Go 里反复出 bug 或缺失的**底层能力**用纯 Rust 重写并暴露成 HTTP 工具面，Go 按需直连。

## 为什么是这些模块

| 模块 | 文件 | 对应 Go 侧问题 |
|---|---|---|
| 零依赖 JSON | `src/json.rs` | 交叉编译到手机不引 serde，离线可 build，无 proc-macro |
| DSML/工具调用归一化 | `src/toolcall.rs` | `……` bug 根因：模型把 `<tool_call>` / `<｜｜DSML｜｜ …>` 泄进正文，正则漏匹配 → 整段 XML 发给用户，或剥过头 → 空正文兜底「……」 |
| ΔState（agenda + trace） | `src/state.rs` | LOOP_DESIGN 里「Reflect 写 ΔState 喂回下一轮」的持久化落点；append-only JSONL、坏行跳过、崩溃不丢 |
| 有界优先队列 | `src/queue.rs` | 用户 Signal 永远先于自省/议程；低优先满则丢、用户满则等 |
| 受控执行 | `src/exec.rs` | Go 的 `run_shell` 走 `sh -c` 字符串，模型漏 DSML 会把垃圾当命令；这里改成 program+args 数组、白名单、超时 kill、输出截断 |
| HTTP sidecar | `src/sidecar.rs` | 把上面五块变成 `rs_*` 工具，Go 注册进工具表即可调用 |

**设计取舍**：纯 `std`、零第三方 crate。理由——手机是 ZeroTermux + proot Debian（arm64），
`cargo build --offline --target aarch64-unknown-linux-musl` 不依赖 registry、不依赖系统 libc 版本、
不依赖 MSVC/GCC 链接器（rust-lld 自带），产出一个静态单文件扔进去就能跑。

## 构建

```powershell
# 本机测试（Windows 有 MSVC 时用默认；只有 GNU 工具链时显式指定）
cargo test --offline --manifest-path qqbot-rs\Cargo.toml
cargo +stable-x86_64-pc-windows-gnu test --offline --manifest-path qqbot-rs\Cargo.toml

# 本机 release
cargo build --offline --release --manifest-path qqbot-rs\Cargo.toml

# 手机 arm64 静态二进制（需先 rustup target add aarch64-unknown-linux-musl）
cargo build --offline --release --manifest-path qqbot-rs\Cargo.toml `
  --target aarch64-unknown-linux-musl
# 产物：qqbot-rs\target\aarch64-unknown-linux-musl\release\qqbot-rs
```

推到手机（沿用现有 adb 链路，`192.168.3.172:5555`）：

```powershell
$adb = 'C:\Users\Admin\AppData\Local\Android\Sdk\platform-tools\adb.exe'
& $adb push qqbot-rs\target\aarch64-unknown-linux-musl\release\qqbot-rs /sdcard/Download/qqbot-rs
# 进 ZeroTermux 的 proot Debian 后：cp 到 /root/deploy/qqbot-rs/ && chmod +x
# 先自检再起服务：./qqbot-rs --selftest
```

> 注意：musl 静态二进制在 proot 里不需要容器里装 glibc；这与 Go 用 `CGO_ENABLED=0` 同理。

## 运行

```bash
./qqbot-rs --selftest                                  # 内置 40+ 断言，不开端口
./qqbot-rs --addr 127.0.0.1:8093 --data /root/deploy/qqbot-rs/data
```

`--data` 给定时 ΔState 落盘到 `<dir>/agenda.jsonl` + `<dir>/trace.jsonl`；不给则纯内存
（测试/临时用途）。端口只绑回环，不暴露到公网。

## 端点

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/healthz` | 存活 + 能力清单 + 队列深度 |
| GET | `/tools` | OpenAI function schema，10 个 `rs_*` 工具 |
| POST | `/normalize` | `{content, tool_calls?}` → 剥净的正文 + 提升出的工具调用 + `saw_marker` |
| POST | `/exec` | `{program,args,timeout_ms?,max_bytes?}` → 受控执行结果 |
| POST | `/state/agenda` | `{goal,blocker?,hint?,tried?}` → 追加断点（同目标未结案去重） |
| GET | `/state/next` | 最该先做的待办，含续做 `prompt` |
| POST | `/state/done` | `{id}` → 结案 |
| GET | `/state/all` | 全部议程 |
| GET | `/state/traces?n=20` | 最近痕迹 |
| POST | `/state/trace` | `{kind,key?,why?,answer?,tried?}` → 写一条痕迹 |
| POST | `/queue/push` | `{priority:"user"\|"low",text?,key?,msgs?,agenda_id?}` → 入队 |
| GET | `/queue/stats` | hi/lo/dropped |
| GET | `/evolve/health` | gateway / cordis / state 三依赖真实存活 |
| POST | `/evolve` | `{goal,rounds?,name?,timeout_ms?}` → 生成→装载→查表→实跑的完整成长 |
| POST | `/evolve/next` | 取 ΔState 最该做的一条，直接跑成长循环 |
| GET | `/autonomy/status` | ticker running / interval / rounds / cycles / last |
| POST | `/autonomy/start` | 调间隔与轮数（ticker 本身进程启动时已自动拉起） |
| POST | `/autonomy/once` | 同步跑一轮：有断点接着改，没有就自己立项 |

### `rs_*` 工具清单

`rs_normalize` / `rs_exec` / `rs_agenda_add` / `rs_agenda_next` / `rs_agenda_done` /
`rs_agenda_all` / `rs_trace_recent` / `rs_trace` / `rs_evolve` / `rs_autonomy_once`
（`/tools` 返回完整 parameters 定义，Go 直接转成 `tools` 数组传给网关）。

## Go 侧接入（**未改动，给后续接的人**）

`qqbot/dynamic_tools.go` 里 `FetchDynamicDefs` 现在只拉 Cordis 的 `/tools`。补一段并行拉取即可：

```go
// 伪代码：与 Cordis 并列，失败只降级不影响主链路
resp, err := http.Get("http://127.0.0.1:8093/tools")
// 把 rs_* 的 function 定义追加进 defs；cordis_host 为空时也照样能拿到
```

回复链路最小接入点（收益最大、改动最小）——把 `chatFast` 里的
`normalizeTextToolCalls` / `stripTextToolCalls` 换成一次 `POST /normalize`：

```go
// 伪代码
n := rsNormalize(msg.Content, msg.ToolCalls)   // 8093 /normalize
if n.SawMarker && strings.TrimSpace(n.Content) == "" {
    // 明确是「模型想调工具但写漏了」，升级 EXPLORE 或给人话兜底，
    // 而不是回「……」
}
msg.Content = n.Content
msg.ToolCalls = n.ToolCalls
```

`cordis_host` 保持现有语义（空 = 动态工具全给「引擎没开」人话）；**8093 这条不受它控制**，
`rs_*` 始终可用，这样即使 Cordis 挂了，解析/ΔState/受控执行这层仍在。

## 自成长引擎（2026-11-14 跑通，非计划）

Rust sidecar 不依赖 Go bot，自己就能完成「感知 → 生成 → 装载 → 验证 → 反思 → 再探索」：

```
httpc.rs   纯 std HTTP/1.1 客户端，只连回环；RS_GATEWAY_KEY 从环境变量读，不落盘
evolve.rs  DeepSeek 生成 .mjs → Cordis /write → GET /tools 确认 → POST /invoke 实跑
           → 成功结案 / 失败把原因喂回模型重试、写回 ΔState 断点
autonomy.rs 无人值守 ticker：有 open 议程就接着改（带 tried/blocker/hint 跨 tick 反思）；
            空议程就让 DeepSeek 自己立一个探索目标（ideate）；到上限就只消化议程
```

三个依赖端点：`7863/v1/chat/completions`（DeepSeek）、`8091`（Cordis）、`8093`（自己的 ΔState）。
`/evolve/health` 一次报三个真实存活状态，不猜。

关键设计：
- **装上了不算成长，`/invoke` 跑出结果才算**。`sample_args()` 按工具 schema 造示例参数
  （string→合法 JSON / number→42 / enum→第一个值），不再用空 `{}` 让带必填参数的插件蒙混过关。
- **失败闭环**：全轮失败关掉旧 agenda、写新断点（含 blocker + 改法线索 + 最后一版代码），
  下个 tick 的 `initial_feedback()` 把 tried/blocker/hint 拼回第一轮 prompt。
- **防膨胀**：`RS_AUTONOMY_MAX_PLUGINS`（默认 12）按 `plugin__<name>__` 前缀数卡住，
  避免把 Go 侧 10000 字符 tool schema 预算撑爆。
- ticker 的 ΔState 读写直接走本地 `State`，**不绕自己的 HTTP**（进程内自洽，HTTP 挂了也能长）。

新增端点：`GET /evolve/health`、`POST /evolve`、`POST /evolve/next`、
`GET /autonomy/status`、`POST /autonomy/start`、`POST /autonomy/once`。
新增工具 schema：`rs_evolve`、`rs_autonomy_once`。CLI 另加 `--evolve "需求" --rounds N`。

环境变量：`RS_GATEWAY` / `RS_GATEWAY_KEY` / `RS_MODEL` / `RS_CORDIS` / `RS_SELF` /
`RS_AUTONOMY_AUTO`（=0 关 ticker）/ `RS_AUTONOMY_INTERVAL`（秒，默认 3600）/
`RS_AUTONOMY_ROUNDS`（默认 3）/ `RS_AUTONOMY_MAX_PLUGINS`（默认 12）。
**凭据只在进程内存里，脚本/仓库/配置一律不写。**

## 验证状态（2026-11-14 03:1x 实测，最终版）

| 项 | 结果 |
|---|---|
| `cargo +stable-x86_64-pc-windows-gnu test --offline` | **58 passed / 0 failed** |
| Windows `qqbot-rs.exe --selftest` / 手机 aarch64 `--selftest` | **49 passed / 0 failed** |
| 交叉编译 `aarch64-unknown-linux-musl` | 静态 ELF AArch64 **650288 B**，零 cc / NDK / musl-gcc |
| `/evolve/health` | gateway / cordis / state 全 `true`，model `cn:deepseek-v4-flash` |
| `POST /evolve` 真实自成长 | DeepSeek 生成 `rstime` → `/write` → `/tools` 出现 → `/invoke` 返回真实 UTC 时间戳，2.5s |
| `POST /autonomy/once` 议程驱动 | `source=agenda` → 长出 `rshash`，议程 `done`，写 `evolve`+`autonomy_ok` 两条痕迹 |
| `POST /autonomy/once` 空议程 | `source=ideated` → 自己立项「UUID v4」→ 长出 `uuidgen` → 返回真 UUID |
| **无人值守 ticker** | 进程启动自动 `started=true running=true`；`cycles:1` 自己立项 `base64-codec`，随后 `jsonfmt`、`textstats`（合法样本跑出 `lines:1 characters:7 words:1`） |
| **Go 主 bot 消费 Rust 长的工具** | 私聊事件 → `[explore] 进探索循环` → `tool: plugin__rshash__run({"input":"hello"})` → 回复摘要与 `sha256sum hello` **完全一致** (`2cf24dba…b9824`) |
| Cordis 工具表 | 从最初 **3 插件/4 工具** 自长到 **9 插件/10 工具** |
| ΔState 落盘 | 容器内 `agenda.jsonl` / `trace.jsonl` 实际写入，跨进程重启可重载 |

手机上跑的是 `phone-restart.sh`：`RS_AUTONOMY_AUTO=1`、`RS_AUTONOMY_INTERVAL=1800`、
`RS_AUTONOMY_MAX_PLUGINS=12`；`qqbot-rs` PID 见 `/sdcard/Download/rs-restart.txt`。

交叉编译配置在 `qqbot-rs/.cargo/config.toml`：**cargo 只从 cwd 往上找 config，不从
`--manifest-path` 的目录找**，所以构建必须 `cd qqbot-rs` 再执行，或带 `--config`。

启动脚本：`phone-selftest.sh`（自检）、`phone-deploy.sh`（`.new` + 自检）、
`phone-restart.sh`（替换 + 带凭据重启 + 自动 ticker）、`phone-start.sh`（旧版纯常驻）。
推进手机后按 Termux 驱动模式执行：
`adb shell monkey -p com.termux ...` → `input text 'bash /sdcard/Download/xxx.sh'` → `input keyevent 66`。
坑：Termux 交互 shell 里 `export RS_GATEWAY_KEY=... RS_AUTONOMY_AUTO=1` 才会被子 shell 继承；
`phone-restart.sh` 里其余变量都给了回环默认值，别依赖调用方 export。

## 不改动的部分（明确边界）

- `qqbot/` 下所有 Go 文件、`cmd/main.go`、`go.mod` —— 一行未动，`TestSelfThink` 的红状态保持原样
- `/root/deploy/qqbot/`（Go 主 bot）线上二进制 —— 未推送、未重启；但 `/root/cordis/plugins/`
  被自成长引擎**新增了 6 个 `*.mjs`**，Go bot 的 `buildTools()` 每轮拉 `/tools` 自动消费，无需改一行 Go
- 8090 / 8091 / 8092 / 7863 端口与原有 adb forward —— 未动；**新增** `18093→8093`
- `LOOP_DESIGN.md`、`WORKFLOW.md`、`AGENTS.md` —— 未改

Go 侧 `dynamic_tools.go` / `chatFast` 的接入仍是伪代码段，**未改 Go 源码**。
自成长链路完全由 Rust sidecar 独立驱动，Go 侧只是作为既有消费者被验证可用。
