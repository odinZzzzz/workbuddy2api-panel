# 路线图（PM 视角）

本文件是这个分支的**迭代台账**：当前基线指标、已交付能力、以及按性价比排序的
PR 目标。规则很简单——每次只推一个 PR，落地后回写实测指标，再挑下一个。

## 基线指标（2026-10-30 实测，Windows 本机 / 部署机 ct-game.com）

| 指标 | 数值 | 测量方式 |
|---|---|---|
| 冷编译（清 cache，`-p 1`） | **40s** | `go clean -cache` 后 `go build ./cmd/server` |
| 热编译 | **3s** | 同上，不改源码重编 |
| linux/amd64 交叉编译 | **46.7s** / 产物 **9.43 MB**（引入 ECharts 后 10.43 MB） | `pwsh scripts/build.ps1 -Target linux` |
| 启动到首个健康响应 | **510ms**（3 次中位：610/509/510） | 起进程后轮询 `/healthz` 计时 |
| 账号池 | 8 个账号（cn + global 双域） | `/status` |
| 面板视图 | 9 个（账号池/仪表盘/令牌/用量/积分构成/任务中心/模型与档位/配置/运行日志） | 面板导航 |
| 部署耗时 | **~25s**（上传 + 重启 + 自检） | `pwsh scripts/deploy.ps1` |

> 启动已经不慢（510ms 里大半是进程加载与配置解析），所以**不再为启动做微优化**；
> 真正的痛点是「编译要记得加 `-p 1`」和「部署靠手敲」，本轮已用脚本固化。

## 已交付（按时间倒序）

| 提交 | 内容 | 价值 |
|---|---|---|
| 2027-01-02 · PR-10 | **把分钟时序写盘移出请求路径**：`Record` 只发送容量 1 的合并信号，`seriesWriter` 后台单 worker 异步原子落盘；`Close` 停止 worker 并同步刷出尾部快照。新增 `TestSeriesPersistenceDoesNotBlockRecord` 验证持锁阻塞写盘时首条/跨分钟 `Record` 仍快速返回，后台合并两份快照、重启恢复成功；相关用例 `-race×3` 通过，`reqlog` 覆盖率 **81.4%**（闸门通过）。 | 请求处理线程不再等待时序磁盘 IO，关闭/重启仍能恢复完整分钟曲线。 |
| 2027-01-01 · PR-9 | **按天下载包含全部轮转分片**：`requestLogsDays` 识别 `requests-YYYY-MM-DD[.N].jsonl` 并去重；`requestLogsDownload` 按数字序号合并全部分片流式输出，只剩轮转分片（无基准文件）也能下载，非法文件名与 `request-series.json` 不会混入。新增回归覆盖 `.1/.2/.10` 顺序、仅分片日期、非法/异日文件过滤和 404 可用日期；面板覆盖率 88.3%（闸门通过）。 | 按天下载不会漏掉轮转出去的请求日志，日期选择也不会丢失只剩分片的日期。 |
| 2026-12-31 · PR-11 | **限制时序恢复的数据范围**：`loadSeries` 校验文件版本（未知版本忽略）、24 小时窗口（过期/未来分钟跳过）、请求/错误/耗时的自洽性（`requests<=0`、负耗时、`errors>requests` 跳过）；合法点恢复后不会把脏点写回下一次快照，内存点数不超过 1440。新增 3 个用例覆盖脏点、未知版本和 2000 点裁剪；`reqlog` 覆盖率 80.6%→**80.8%**。 | 损坏或异常时序文件不会污染重启后的曲线与后续落盘。 |
| 2026-12-31 · PR-8 | **按完成时间统计吞吐**：QPS、单秒峰值与分钟点共用 `Record` 记账时刻，明细、归档及筛选保留开始时间。固定时钟模拟 70 秒跨日请求与短请求同秒结束，10 秒 QPS 从 0.10 修正为 0.20，60 秒 QPS 从 0.02 修正为 0.03（保留两位），峰值从 1 修正为 2；同槽覆盖及跨分钟落盘回归也通过，相关用例重复 10 次通过。 | 长请求不再漏计或覆盖当前秒的完成量，历史明细仍能按原日期检索。 |
| 本轮（2026-12-29） | **请求指标：显式 QPS + 分钟级持久化时序（REVIEW 长期 #8）**：`internal/reqlog` 新增整秒桶滚动窗口，`Snapshot` 暴露 `qps`（最近 10 秒完成数 / 10）、`qps_1m`（最近 60 秒 / 60）、`qps_peak`（启动以来单秒峰值）与 `series`（最近 60 分钟 requests/errors/error_rate/avg_duration_ms/max_duration_ms，升序）；新增 `GET /panel/api/request_series?minutes=`（默认 60、上限 1440）；分钟聚合在启用归档时首次写入与每次跨分钟原子落盘到 `request-logs/request-series.json`（保留 24h，重启恢复，损坏文件忽略）；面板运行日志摘要显示 QPS 与峰值。新增 `metrics_series_test.go` 6 个用例（QPS 滑窗/峰值、分钟聚合、Close 落盘与重启恢复、换分钟触发落盘、损坏文件忽略、并发读写）并扩展 panel 快照/时序接口断言；`reqlog` 覆盖率 77.2%→**80.7%**，闸门阈值 70%→80% | 请求速率与延迟/错误率分钟曲线可观测、重启可恢复 |
| 本轮（2026-12-28） | **qqbot 梅花易数 / df 资讯缓存测试 + 闸门棘轮**：新增 `qqbot/meihua_more_test.go`（MeihuaByText 字数起卦 / 空问题回落时间起卦、TrigramPair、shortOf、asciiHexagram、meihuaSummary）与 `qqbot/df_client_test.go`（可注入 Transport：News 首次 fetch / TTL 缓存命中 / ttl=0 刷新 / 失败回退旧数据 / 无缓存失败报错），qqbot 覆盖率 73.9%→**74.8%**；`coverage-gate.sh` 的 qqbot 阈值 73%→74% | 占卜起卦与官网资讯缓存 TTL/失败回退路径有回归保护 |
| 本轮（2026-12-28） | **提交前卫生：补齐 .gitignore 构建产物规则**：`qqbot-rs/target/`（上千编译中间件）、`qqbot/qqbot-linux-arm64-*` / `qqbot-arm64`、`qqbot/*.log` / `*.png`、`qqbot/adb-debug-status.json`、`cover*.out`、`/cover-panel`；并清理本次遗留的 `cover-panel`/`cover-upstream.out`/`cover.out`；`git status` 未跟踪文件 **1454 → 176**（剩下几乎全是源码/测试） | 为提交/推送铺路：`git add -A` 不再混入构建产物与运行日志 |
| 本轮（2026-12-28） | **qqbot 图表渲染测试 + 闸门棘轮**：新增 `qqbot/chart_more_test.go` 3 个用例（ellipsize rune 截断、RenderTiles 空输入报错/perRow 越界回落/PNG 输出、RenderEventList >8 截断/PNG 输出、drawIcon nil 与正常绘制），qqbot 覆盖率 72.7%→**73.9%**；`coverage-gate.sh` 的 qqbot 阈值 72%→73% | 密码卡/活动日历等图片渲染路径有回归保护 |
| 本轮（2026-12-28） | **qqbot 归档 admin 成功路径 + 闸门棘轮**：新增 `qqbot/admin_archive_extra_test.go`（复用 fakeOneBot/mkMsg：adminArchiveSync 拉取 2 条 → adminArchive 全量 2 条 / q 过滤 1 条 → adminArchiveStats 200 ok），qqbot 覆盖率 72.5%→**72.7%**；`coverage-gate.sh` 的 qqbot 阈值 71%→72% | QQ bot 归档查询/同步接口的成功路径有回归保护 |
| 本轮（2026-12-28） | **qqbot admin 处理器测试 + 闸门棘轮**：新增 `qqbot/admin_extra_test.go` 4 个用例（adminSaveConfig 非法 JSON/空 patch/合法 patch 生效+落盘+model 不清空、adminForget 400/400/200、StartAdmin 守卫（未配置/非回环无 token 拒绝）、adminPage 与 archive 三接口 nil 501），qqbot 覆盖率 71.2%→**72.5%**；`coverage-gate.sh` 的 qqbot 阈值 70%→71% | QQ bot 管理接口鉴权守卫与配置热更新有回归保护 |
| 本轮（2026-12-28） | **qqbot 子模块测试 + 闸门棘轮**：新增 `qqbot/small_helpers_test.go` 7 个用例（agendaLess 比较 + AgendaItem.Prompt 渲染、isBareImageName 表驱动、messagesHaveImages、freshGatewayConversation uuid v4、Archive.Start 早退、Bridge.Archive getter、adminScoreRun/adminScoreTrend），qqbot 覆盖率 70.5%→**71.2%**；`coverage-gate.sh` 的 qqbot 阈值 65%→70% | QQ bot 侧纯函数与评分管理接口有回归保护 |
| 本轮（2026-12-28） | **runAutoAll 主路径测试 + 闸门棘轮**：新增 `autotask_autoall_test.go` 2 个用例（runAutoAll 完成路径：chat_5 2/5 → 补报 3 条 → 回读 5/5 claimable → 自动领奖 +7 分 +3 能，其余动作 skipped；已领取的 chat_5 → skipped），panel 覆盖率 87.1%→**88.4%**；`coverage-gate.sh` 的 panel 阈值 86%→87% | 一键完成全部可自动任务的编排路径有回归保护 |
| 本轮（2026-12-28） | **runBlackCat 时钟注入 + requestLogs 过滤测试 + 闸门棘轮**：`autotask.go` 加 `blackCatNow` 可注入时间源（测试固定时间覆盖白天/夜间，不再受运行时刻影响）；新增 `requestlogs_filter_test.go`（limit 默认/非法/上限钳制、outcome 精确 + 其它包含过滤、from/to 区间、空结果 []、未接线 501），panel 覆盖率 86.6%→**87.1%**；`coverage-gate.sh` 的 panel 阈值 85%→86% | 夜间任务判定可确定性回归；请求日志过滤有回归保护 |
| 本轮（2026-12-28） | **OAuth 登录流程测试 + 闸门棘轮**：`login.go` 的 `upstreamBaseCN`/`upstreamBaseGlobal` 由 const 改 var（默认值不变，测试可注入）；新增 `login_flow_test.go` 4 个用例（loginStart cn/global/上游失败；loginPoll 成功完成：凭证落盘+入池+余额、state 消费；pending/空 token/非法 uid/缺 uid），panel 覆盖率 84.0%→**86.6%**；`coverage-gate.sh` 的 panel 阈值 83%→85% | 面板添加账号的 OAuth 设备授权流程有回归保护 |
| 本轮（2026-12-28） | **micro-branch 测试 + 格式/竞态卫生 + 闸门棘轮**：新增 `autotask_micro_branches_test.go` 3 个用例（runFirstBuddy 门槛未过/同意协议失败/领取失败；runBlackCat 白天分支（夜间 skip，skip 时 panel 覆盖 83.9%）；taskByCodeWaiting 未找到）；`gofmt -w` 修复 3 个新增测试文件（import_test.go / autotask_run_more_test.go / upstream/parsing_helpers_test.go）；全模块 `go test -race ./...` 通过；panel 覆盖率 83.6%→**84.0%**，闸门 panel 阈值 82%→83% | 格式统一、全模块竞态验证通过，补最后几个分支 |
| 本轮（2026-12-28） | **runModelChat 与静态资源/gzip 分支测试 + 闸门棘轮**：新增 `autotask_modelchat_test.go` 1 个用例（runModelChat 成功 / 对话 500 / 上报失败）、`assets_gzip_extra_test.go` 3 个用例（WebDir 磁盘读取、writeAsset gzip 分支、withGzipAPI 非成功透传与高熵不压缩），panel 覆盖率 82.4%→**83.6%**；`coverage-gate.sh` 的 panel 阈值 80%→82% | SSE 对话动作与静态资源压缩分支有回归保护 |
| 本轮（2026-12-28） | **任务中心队列执行测试 + 闸门棘轮**：新增 `taskcenter_queue_test.go` 2 个用例（startGrowthQueue 成功 → runQueueItems → runGrowthQueued 走 runChat5 已达标 → 自动领奖 +7 分 +3 能，断言 queue item done；账号任务锁被占 → item skipped），panel 覆盖率 78.0%→**82.4%**；`coverage-gate.sh` 的 panel 阈值 76%→80% | 成长任务队列的端到端执行（含队列并发/锁互斥）有回归保护 |
| 本轮（2026-12-28） | **runMiniExpert / 专家包装器测试 + 闸门棘轮**：新增 `autotask_mini_expert_test.go` 2 个用例（runMiniExpert 未下发/已领取/已达标/空市场/accept 后成功/未归账/claimed/上报失败；runExpertLighthouse 与 runValorantExpert 走 runExpertExperience），panel 覆盖率 76.1%→**78.0%**；`coverage-gate.sh` 的 panel 阈值 74%→76% | 小程序专家任务与 lighthouse/valorant 专家链路有回归保护 |
| 本轮（2026-12-28） | **skill / expertBatch 动作测试 + 闸门棘轮**：新增 `autotask_skill_expert_batch_test.go` 3 个用例（runSkillFresh 成功/对话失败/上报失败；runSkillShare 成功/已领取/未下发/上报失败；runExpertBatch + runExpertUse + runExpertTeamUse 成功/空市场/列表失败/上报全失败），panel 覆盖率 73.9%→**76.1%**；`coverage-gate.sh` 的 panel 阈值 72%→74% | 技能分享/加载与专家批量召唤链路有回归保护 |
| 本轮（2026-12-28） | **expert 体验链路测试 + 闸门棘轮**：新增 `autotask_expert_experience_test.go` 2 个用例（假上游：专家市场空列表 + chat SSE 带 requestId；runExpertExperience 基础路径/fallback 已归账/补 craft 仍未动/补 craft 后归账/召唤链失败/无 requestId；acceptExpertTask 成功/未生效/accept 失败），panel 覆盖率 72.5%→**73.9%**；`coverage-gate.sh` 的 panel 阈值 70%→72% | 体验专家链路（含 LOCAL→craft 兜底）有回归保护 |
| 本轮（2026-12-28） | **autotask 编排器/包装器测试 + 闸门棘轮**：新增 `autotask_orchestrator_test.go` 4 个用例（mp/sequential 包装器 7 个、accountTaskAuto 全分支含成功自动领奖、runAutoAll 缺任务跳过+批量接受、accountTaskAutoAll 404/409/成功），panel 覆盖率 67.3%→**72.5%**；`coverage-gate.sh` 的 panel 阈值 65%→70% | 任务一键完成的编排路径有回归保护 |
| 本轮（2026-12-28） | **Sequential 任务链路测试 + 闸门棘轮**：新增 `autotask_sequential_test.go` 2 个用例（runSequentialEventTask / runMPMiniChatTask，用状态化假上游覆盖未下发/已领取/达标领奖/accept 未生效/primary 失败/轮询未点亮/fallback 达标/claimed/领奖失败/上报中断），panel 覆盖率 63.8%→**67.3%**；`coverage-gate.sh` 的 panel 阈值 62%→65% | mp/Sequential 任务闭环有回归保护 |
| 本轮（2026-12-28） | **autotask 更多 run* 动作测试 + 闸门棘轮**：新增 `autotask_run_more_test.go` 3 个用例（runPlaybookPrompt/runCreateCanvas/runTemplateUse/runAppearance 成功+失败；expertTaskAdvanced 立即达标/轮询达标/耗尽/查询出错），panel 覆盖率 62.0%→**63.8%**；`coverage-gate.sh` 的 panel 阈值 60%→62% | 更多任务动作与回读判定有回归保护 |
| 本轮（2026-12-28） | **autotask run* 动作测试 + 闸门棘轮**：新增 `autotask_run_test.go` 4 个用例（runChat5 差额上报/已达标/任务不存在/上报失败/默认 target=5；runRichMeow、runBuddyApp、runAutomationCreate、runLibraryRead 的成功+上游失败；runFirstBuddy 成功+前置上报失败），panel 覆盖率 60.0%→**62.0%**；`coverage-gate.sh` 的 panel 阈值 58%→60% | 任务自动化的上报动作路径有回归保护 |
| 本轮（2026-12-28） | **autotask 任务定位/accept 测试 + 闸门棘轮**：新增 `autotask_bycode_test.go` 3 个用例（taskByCode 双口径与上游失败、taskByCodeWaiting 已达标立即返回/轮询达标/预算耗尽/轮询失败保留原结果、acceptWithVerifyMP 回读生效/重试一次/始终未生效/accept 报错），panel 覆盖率 58.2%→**60.0%**；`coverage-gate.sh` 的 panel 阈值 55%→58% | 任务自动化的任务定位与接受验证路径有回归保护 |
| 本轮（2026-12-28） | **taskcenter 测试补齐 + 闸门棘轮**：新增 `taskcenter_extra_test.go` 6 个用例（growthPending 表驱动、tasksScanAll 假上游 + disabled 跳过、tasksRunQueue 无待办/冲突 409、队列 helper 与 tasksQueueStatus、acceptPendingTasks、schoolVouchers 含 global 分支），panel 覆盖率 51.6%→**58.2%**；`coverage-gate.sh` 的 panel 阈值 50%→55% | 任务中心扫描/队列主路径有回归保护，闸门随覆盖率上调 |
| 本轮（2026-12-28） | **CI 补 qqbot-rs 的 Rust 测试 job**：`qqbot-rs/`（零外部依赖的 Rust sidecar，~58 个单测）此前 CI 完全没跑；新增 `rust-test` job（`dtolnay/rust-toolchain@stable` + `working-directory: qqbot-rs` + `cargo test --offline`），`build` / `publish` 改为依赖它。本机用 `stable-x86_64-pc-windows-gnu` 工具链 + gnulibs 链接库实跑：**58 passed**。 | Rust sidecar 链路纳入每日测试闸门 |
| 本轮（2026-12-28） | **CI 闸门补全 qqbot 子模块**：根模块 `go test ./...` 不含 `qqbot/`（独立 go.mod、76 个测试文件，此前 CI 完全没跑）；`scripts/coverage-gate.sh` 现在两个 module 都跑并各自过阈值（根 11 个关键包 + qqbot 包 65%，实测 70.5%），`go vet` 也同时检查 `qqbot/`；本地 Git Bash 实测两模块全部 PASS | QQ bot 链路纳入每日测试闸门 |
| 本轮（2026-12-28） | **CI 闸门落地（REVIEW 中期 6）**：`go-binaries.yml` test job 新增 `go vet` 步骤，并以 `scripts/coverage-gate.sh` 取代裸 `go test`——全量 `go test -cover ./...` + 11 个关键包覆盖率阈值（panel 50 / upstream 75 / httpauth 90 / livecfg 90 / redisstore 85 / pool 75 / server 70 / scheduler 70 / tokenstore 70 / reqlog 70 / usage 80），低于阈值即失败；本地 Git Bash 实测 PASS 与失败退出码均符合预期 | 覆盖率不回退的自动闸门（推送后生效） |
| 本轮（2026-12-28） | **panel 接口测试补齐（过 50% 目标）**：新增 `handlers_extra_test.go`（ETag/静态资源 304、请求归档 days/download、balance_history、loginPoll 早期校验、批量任务 4 个触发）、`tasks_extra_test.go`（accountTasks/accept/taskAcceptAll/claim、qqbotArchive/Stats 代理、sleepCtx）、`models_extra_test.go`（models 企业端点降级、panelModelEntry、gzip 显式 WriteHeader），panel 覆盖率 38.0%→**51.6%** | 面板任务/归档/模型查询等主路径有回归保护 |
| 本轮（2026-12-28） | **redisstore 真实网络路径测试**：新增 `upstash_fake_test.go`（进程内最小 RESP 假服务，覆盖 New Ping 成功→*Upstash、Ping 失败→Noop、SetBind 默认/自定义 TTL、DelBind、SaveState/LoadState、LoadBinds），redisstore 覆盖率 48.4%→**92.6%** | 可选 Redis 持久化的读写路径有回归保护（不依赖真实 Redis） |
| 本轮（2026-12-28） | **upstream 假上游方法测试**：新增 `network_helpers_test.go` 8 个用例（global base/头注入、GlobalEffortSnapshot 副本、ensureConsoleSystem、roundTripCloseIdle、连登/抽奖、ClaimTrial、MP 任务列表/接受/领奖）+ `misc_methods_test.go` 4 个用例（fetchDoc nil/成功/非200、ClaimGift/Compensation、HeatmapYesterdayMissed/UseMakeupCard、ClaimReward Web），upstream 覆盖率 72.7%→**76.1%**（过 75% 目标） | 上游协议方法与 Web 领奖/连登链路有回归保护 |
| 本轮（2026-12-28） | **upstream SSE/解析链路测试**：新增 `parsing_helpers_test.go` 13 个用例（IsEmptyStreamError、num64、attachHintToErrorFrame、finishOnlyFrame、截断参数过滤、usage 缓存 token、trial/claim 解析、global 模型解析、models.dev 文档解析与 backfillMisses），upstream 覆盖率 67.1%→72.7% | 流式收尾、截断过滤与目录解析有回归保护 |
| 本轮（2026-12-28） | **upstream hint 与 model.json 查找链测试**：新增 `hint_catalog_test.go` 9 个用例（GatewayHint 各 ErrKind + 11133/11135、FrameKind/FrameHintFunc、ExtractClientIP、默认 UA、model.json 四级查找链/损坏降级/负缓存），upstream 覆盖率 63.1%→67.1% | 错误提示与模型目录缓存有回归保护 |
| 本轮（2026-12-28） | **upstream 纯函数与目录测试**：新增 `catalog_helpers_test.go` 11 个用例（parseRetryNumber / promoClock / promoActive / EffortListing / globalEffortMap / ContextWindowListing / MaxOutputTokensListing / InNightWindow / extractEfforts+merge / BlackcatNeed），upstream 覆盖率 58.9%→63.1% | 重试时长解析与模型目录口径有回归保护 |
| 本轮（2026-12-28） | **httpauth 与 redisstore 测试**：新增 `httpauth_apikey_test.go`（VerifyAPIKey 双头 / PresentedKey 表驱动，httpauth 55.6%→100%）+ `redisstore/close_test.go`（goWrite/Close 排空、幂等、零值守卫、Close 后丢弃，redisstore 16.8%→48.4%） | 安全组件与异步写关停语义有回归保护 |
| 本轮（2026-12-28） | **livecfg 与 autotask 纯函数测试**：新增 `livecfg_test.go`（0%→100%，含并发读写）、`autotask_helpers_test.go`（7 个用例：autoActionIndex/isMPTaskCode/acceptStatusOr/taskProgressText/truncateStr/autoActionsWithDynamic 正常+失败路径）；panel 覆盖率 36.4%→38.0% | 热配置与任务动态动作有回归保护 |
| 本轮（2026-12-28） | **panel 只读接口与账号运维测试**：新增 `panel_handlers_test.go` 9 个用例（overview / logs / request_metrics / usage / packages / 账号 disable-revive-pause-resume / remove / checkin / balance / 纯函数映射），panel 覆盖率 30.2%→36.4% | 面板运维主路径有回归保护 |
| 本轮（2026-12-28） | **panel 导入路径回归保护**：`importCockpit` 0%→87.8%（新增 `import_test.go` 4 个用例：CN/global 正常导入、无效账号跳过、400/413 坏请求、落盘失败计 skipped）；panel 覆盖率 27.2%→30.2%（REVIEW 待办 #5 三条主路径补齐） | 面板导账号主路径有测试兜底 |
| 本轮（2026-12-28） | **后台 goroutine panic 兜底**：scheduler 剩余 4 处补 `safego.Recover`（retry 循环 / 任务族 / 余额单账号 / 余额循环）+ `safego_recover_test.go` 4 个回归用例（REVIEW 待办 #3） | 后台任务 panic 只记日志，不再带崩整个网关 |
| 本轮 | `scripts/build.ps1` / `scripts/deploy.ps1` / 本文件 | 编译与部署各一条命令，消除"忘加 -p 1 就 OOM"和"部署漏自检" |
| 本轮 | **ECharts 仪表盘**（vendor 5.5.1 同源嵌入 1.03MB，动效+双轴+tooltip，SVG 兜底） | 图表可交互；实测修掉 canvas 高 0 的渲染 bug |
| 本轮 | **令牌持久化加固**：结构变更同步写、用量合并写（2s）、fsync + 退出 Flush | 每请求不再重写 tokens.json；立刻重启不丢用量 |
| 本轮 | **优雅退出**：`server.shutdown_timeout`（默认 15s）+ 主协程等 drain 完成 + systemd `TimeoutStopSec=30` | 重启不再硬切在途流式请求 |
| 本轮 | **前端渲染闸门**：`scripts/debug-panel.js` 扩到 9 视图 × 空/单条/异常三态（83 项断言），`go test` 直接跑它 | 改完不用肉眼看；改坏会红 |
| 本轮 | **归档下载**：`/panel/api/request_logs/{days,download}`（严格 day 校验防穿越、404 附可用日期） | 不用再 ssh 上去翻 JSONL |
| 本轮 | **配置报错可操作**：`parseDur` 统一 11 个时长字段，报错带字段名+当前值+示例 | 少一轮"改完再启动再失败" |
| 本轮 | **令牌级限流**：`rpm`（60s 滑动窗口）+ `max_concurrency`（在途闸门），超限 429 + `Retry-After`；面板可建/改/看 | 一个客户端打不满共享账号池 |
| 本轮 | **余额趋势**：`internal/balancehist` 采样（复用余额刷新节奏，JSONL 7 天保留）+ `/panel/api/balance_history` + 仪表盘堆叠面积图 | 能看出谁在掉积分、掉多快 |
| 本轮 | `scripts/api-smoke.ps1`（32 项接口探针） | 令牌配额/白名单/过期/删除、兼容层边界、鉴权、参数边界一次跑完 |
| 本轮 | Anthropic 错误信封修正 | 网关侧 401/403/429 改写成 `{type:error,error:{type:类别,code,message}}` |
| 本轮 | `scripts/debug-panel.js` | 无浏览器也能验渲染：vm + DOM 桩直接调 render 函数断言产出（令牌 11 项 / 仪表盘 8 项） |
| `1fb99e9` | 未实现端点回 501 + 端点清单 | 客户端不再把"本网关不提供该协议"误读成网关故障 |
| `1595ef8` | 多令牌（API Key）管理 | 对齐 one-api/new-api：多 key 独立启停/配额/白名单/用量 |
| `4be762e` | 面板「仪表盘」 | 在途流量 + 每分钟积分消耗 |
| `2729252` | 降级窗口改为「重试成功后锁定」+ 可配自愈 TTL | 一次误报不再污染全天；默认 30m 自愈 |
| `38d5802` | 到期提醒与选号同口径 + 同类型账号按最早到期优先 | 快过期积分不再白作废 |
| `3c64432` | Anthropic Messages 兼容层（`/v1/messages`） | Claude Code / cc-switch claude 通道直连 |
| `ba35265` | OpenAI Responses 兼容层（`/v1/responses`） | Codex 0.165+ 直连 |

## 下一轮 TODO（2026-12-30 复查）

按优先级每轮选一项。完成后附回归测试和实测结果，再移入「已交付」。

| 优先级 | 事项与依据 | 验收条件 |
|---|---|---|
| P2 · PR-12 | **损坏时序文件隔离与告警**。当前损坏/未知版本只打印日志，下一次成功落盘会直接覆盖，无法保留现场。 | 加载失败时把原文件改名为带时间戳的隔离副本（保留有限份数），在 request_metrics 暴露最近一次时序错误并加回归测试；正常时序仍可继续写入。 |
| P2 · PR-13 | **下载期间轮转/清理的并发稳定性**。下载当前在打开文件前枚举分片，若同时发生轮转或清理，可能中途返回或漏掉新分片。 | 用可控假文件操作/并发 rename 删除验证下载不 panic、不返回半截错误响应；明确区分可重试错误与归档已删除，并补充回归。 |
| P2 · PR-14 | **异步时序写盘失败的可观测与重试**。写盘失败目前只打印日志，下一次信号才重试，面板无法看到错误。 | 注入失败写入器验证错误暴露到 request_metrics、下一信号或 Close 能重试且不忙循环；写盘持续失败时请求路径仍不阻塞。 |

## 已完成的 PR 目标（历史验收标准）

### P0 · 已有基础，收尾即可

**PR-1 启动自检与优雅退出**（小）—— ✅ 已交付（可配 shutdown_timeout + 主协程等 drain + systemd TimeoutStopSec）
- 现状：`systemctl stop` 后进程立即消失，在途流式请求被硬断。
- 做法：`SIGTERM` → 停止接新请求 → 等待在途请求（可配 15s 上限）→ 退出；
  systemd 单元加 `TimeoutStopSec`。
- 验收：压一个长流式请求时重启，客户端能收到完整 `[DONE]` 或明确错误，日志无 panic。

**PR-2 配置校验失败时给出可操作报错**（小）—— ✅ 已交付（时长类字段）
- 现状：`prompt.degrade_ttl` 之类写错会 fail fast，但只报字段名。
- 做法：错误信息带"合法取值示例"与"当前值"，与既有 `checkHourRange` 风格一致。
- 验收：故意写错 3 个字段，报错都能一眼看出怎么改。

### P1 · 能力补齐

**PR-3 令牌级限速（QPS/并发）**（中）—— ✅ 已交付（rpm 滑动窗口 + 并发闸门）
- 中转站标配：每把 key 独立限速，防止一个客户端打满账号池。
- 做法：令牌加 `rpm` 与 `max_concurrency` 字段，令牌维度令牌桶 + 在途计数；
  超限回 429 并带 `Retry-After`。
- 验收：单 key 压测超过 rpm 时稳定 429，其他 key 不受影响。

**PR-4 仪表盘 ECharts 化 + 余额趋势**（中）—— ✅ 已交付（ECharts 5.5.1 + 余额时序采样）
- 现状：仪表盘是手绘 SVG 柱状图，无动画；余额只有当前值。
- 做法：vendor `echarts.min.js`（同源嵌入，CSP 不用放宽）；后端加
  `usage` 之外的轻量余额时序快照（每 5 分钟采样到 `data/balance-history.jsonl`，
  保留 7 天），画 8 账号堆叠面积图。
- 验收：页面有入场动画与 tooltip；能看出"哪些号在掉积分、掉多快"。

**PR-5 `/v1/embeddings` 与未知端点明确 501**（小）—— ✅ 已交付（`1fb99e9`）
- 现状：未知路径 404 无提示，部分客户端把 404 当"网关坏了"。
- 做法：白名单外路径统一 `501 not_implemented`，body 里列出本网关支持的端点。
- 验收：`curl /v1/embeddings` 返回 501 + 端点清单。

### P2 · 工程卫生

**PR-6 面板前端冒烟测试扩展**（中）—— ✅ 已交付（9 视图 × 三态，83 项断言，接入 go test）
- 现状：`frontend_test.go` 只覆盖少数函数。
- 做法：给每个视图的 render 函数补最小断言（空数据/单条/异常数据三态）。
- 验收：故意把某个 render 函数改坏，测试能红。

**PR-7 请求归档的按天滚动 + 面板下载**（小）—— ✅ 已交付
- 现状：JSONL 归档只按容量淘汰，想看某天要 ssh 上去翻。
- 做法：`/panel/api/request_logs?download=1` 直接下载当日归档。
- 验收：面板点一下能拿到当天 JSONL。

## 调试手段

| 场景 | 手段 |
|---|---|
| 后端逻辑 / 协议 | `go test -p 1 ./...` + 线上 curl（`/healthz`、`/status`、目标端点） |
| 覆盖率闸门（CI 同口径） | `GOFLAGS=-p=1 bash scripts/coverage-gate.sh`（根 + qqbot 两个 module；Windows 用 Git Bash；ubuntu 直接 `bash scripts/coverage-gate.sh`） |
| 并发 / 数据竞争 | `CGO_ENABLED=1 go test -race -p 1 -count=1 ./...`（2026-12-28 实测全绿；gcc 在 LLVM-MinGW，`-p 1` 仍是硬约束） |
| 面板渲染（无浏览器） | `node scripts/debug-panel.js`（vm + DOM 桩，直接调 render 函数断言 HTML） |
| 面板真实交互 | `ego-browser` CLI（ego lite 0.6.1.13，本机装在 `C:\Users\Admin\.local\share\ego\active_version_dir\ego-browser.exe`，**不在 PATH**，写全路径）。PowerShell 必须写成 `.mjs` 再 `nodejs -e "await import('file:///...')"` |

### ego-browser 真机调试的四个坑（2026-10-30 实测）

1. `waitForFunction(fn, argument?, { timeout? })` —— **argument 在 options 之前**，顺序写反会报
   `options must be an object`。
2. `confirm()` 会阻塞 CDP：在 `page.evaluate()` 里同步点「删除」会抛
   `PageDialogOpenedError`，必须 `setTimeout(() => btn.click(), 0)` 把点击推到 evaluate
   返回之后，再 `page.acceptDialog()`。
3. 面板原先**没有 hashchange 监听**（只在启动读一次 hash），所以 `goto('#dashboard')`
   停在原视图——已修（本文件所在提交），现在前进/后退与脚本改 hash 都会切视图。
4. **ECharts 需要容器有确定高度**：`.uschart-body` 只有内边距，canvas 会渲染成 0 高
   （实测 `canvas h=0`，图表不可见）；SVG 路径自带 `height` 属性所以不受影响。
5. **视图隐藏时 init 拿到 0 尺寸**：切回该视图必须 `resize()` 一次（放 rAF 里等布局）。
6. **ECharts 分支里 `return` 会跳过后续渲染**：仪表盘主图命中 ECharts 后 `return`，
   放在兜底路径里的「余额趋势」调用因此被跳过（浏览器里整块空白）。离线 harness 只走
   SVG 兜底路径，**这类 bug 只有真机能发现**——所以每个新增图表都要真机过一遍。
7. **连续 `prompt()` 会串成两个对话框**：ego 里要逐个 `acceptDialog`，自动化易卡；对用户
   也啰嗦。改成单次输入 `rpm/并发`（如 `120/8`）后一次交互即可，且可粘贴。
8. `loadTokens()` 等刷新是异步的：断言列表前要 `waitForFunction` 等目标行出现，
   直接读 `innerText` 会读到上一帧（第一轮误判成"列表没刷新"）。

## 迭代循环（自监督）

1. **量化**：跑上表里的指标，与本文件基线比对。
2. **选题**：从 P0→P1→P2 里挑**一个** PR（不并行，避免 diff 互相打架）。
3. **实现**：`go build -p 1` / `go test -p 1 ./...` 全绿；补测试。
4. **验证**：`pwsh scripts/build.ps1 -Target linux` → `pwsh scripts/deploy.ps1`
   → 线上 `/healthz` + 目标接口实测。
5. **回写**：更新本文件「已交付」与基线指标；`git push fork main`。

> 内存约束（已验证两次）：任何 `go build` / `go test` 都必须 `-p 1`，否则
> `compile.exe: fork/exec ... The paging file is too small`。脚本已内置。
