---
id: cli2api-competitor-research
title: Competitor research
scope: [architecture, providers, routing, storage, security, frontend]
status: canonical
read-when: 需要在“自己实现还是复用成熟方案”之间做判断时
summary: 本轮实际核验过的开源 AI 网关及其可借鉴/不可照搬的设计；标注每个结论的核查深度。
related: [docs/ARCHITECTURE_TARGET.md, docs/ARCHITECTURE_SUMMARY.md, docs/audit-report.md, docs/refactoring-plan.md]
last-updated: 2026-12-31
---

# 竞品与开源项目研究（2026-12-23）

## 2026-12-30 在线复核

| 项目 | GitHub 更新记录 | 本轮核对和应用 |
|---|---|---|
| CLIProxyAPI | [v8.1.41](https://github.com/router-for-me/CLIProxyAPI/releases/tag/v8.1.41) | 核对了 [账号冷却实现](https://github.com/router-for-me/CLIProxyAPI/blob/ca3da71e2d62c4a08c41539b24cbb854a0c85db5/sdk/cliproxy/auth/conductor_cooldown.go)，继续在调度层处理重试、换号和冷却。 |
| Sub2API | [v0.2.33](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.33) | 核对了发布说明中有关首段输出超时和切换的改动。CLI2API 新增角色声明帧之后收到可重试错误的回归。 |
| Bifrost | [路由插件 v1.4.6](https://github.com/maximhq/bifrost/releases/tag/plugins/routing/v1.4.6) | 对照 [流式回归用例](https://github.com/maximhq/bifrost/blob/74ee83a43a9b656f7fb4623e8badeae00e7fb822/core/streamfallback_test.go)，验证响应已提交后继续使用当前流的错误语义。 |
| CC Switch | [v4.0.65](https://github.com/farion1231/cc-switch/releases/tag/v4.0.65) | 对照 [客户端配置入口](https://github.com/farion1231/cc-switch/blob/0263bbd149451920325bb4fcaa30c52ce78e9a8b/README.md)，让控制台使用客户端自己的密钥测试对应协议和权限。 |
| LiteLLM | [v1.116.0](https://github.com/BerriAI/litellm/releases/tag/v1.116.0) · 2026-12-29 | 发布说明和 [工具名重建器](https://github.com/BerriAI/litellm/blob/2bcc4599be251664695a92a41050165bf97aea86/litellm/litellm_core_utils/streaming_chunk_builder_utils.py) 核对了 refusal 分片保留与工具名 piece assembly。另读了 [HTTP client TTL issue #24929](https://github.com/BerriAI/litellm/issues/24929)，将共享客户端缓存的淘汰与生命周期列为审查重点。CLI2API 新增三协议回归并修复名称截断、refusal 文本丢失和 Qoder Bridge 代理竞态。 |
| Bifrost | [transport v2.10.0](https://github.com/maximhq/bifrost/releases/tag/transports/v2.10.0) · 2026-12-28 | 对照 [网络配置说明](https://github.com/maximhq/bifrost/blob/dev/docs/deployment-guides/config-json/client.mdx)，复核代理配置与共享 transport 的边界。最新 transport 发布继续修复流式执行和路由边界，本轮保持首个输出后的终止和错误诊断回归，不以项目宣传性能数作本机对照。 |

## 2026-12-31 GitHub 活跃度复核

以下星标和推送日期来自 GitHub 仓库 API，日期为 UTC。此前已做源码级比较的项目继续作为路由与协议回归的参考。

| 项目 | 星标 | 最近推送 |
|---|---:|---|
| [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) | 61,551 | 2026-12-30 |
| [Sub2API](https://github.com/Wei-Shaw/sub2api) | 48,412 | 2026-12-31 |
| [Bifrost](https://github.com/maximhq/bifrost) | 10,772 | 2026-12-31 |
| [New API](https://github.com/QuantumNous/new-api) | 54,455 | 2026-12-30 |
| [LiteLLM](https://github.com/BerriAI/litellm) | 66,445 | 2026-12-31 |
| [CC Switch](https://github.com/farion1231/cc-switch) | 165,328 | 2026-12-30 |

在 New API 当前提交复核了 RelayKit 的 OpenAI 响应类型。CLI2API 的拒答修复用官方 SDK 字段确认协议含义，以本仓库的三入口回归和浏览器测试验证。 [New API 固定提交](https://github.com/QuantumNous/new-api/blob/910718fc6bc3e70d3acfce74ddea47fd8d0556f6/relaykit/dto/openai_response.go) · [本仓库审计 §2.97](audit-report.md#297-兼容入口与控制台丢失模型拒答本地修复)

## 0. 核查深度说明

本文只写本轮真正核验过的内容。源码结论固定到 2026-12-23 当天读取的 commit；本轮没有运行竞品的测试或 benchmark。深度分三档：

- **README/仓库页核验**：打开仓库页面并阅读项目描述、功能清单、目录结构与部署说明。不声称读过其源码。
- **源码核验**：读过固定 commit 的核心代码和测试。只对明确列出路径的功能下结论，不把测试名写成测试通过记录。
- **未核验**：仅凭名称无法确认，或本轮未打开。

CLI2API 与这些项目的关系不是“追赶功能”，而是“个人单用户网关”。凡是需要多租户、计费、Redis 集群的设计，这里都视为**不适用**。

## 1. 逐个核验结果

### 1.1 New API — `https://github.com/QuantumNous/new-api`

- 状态：公开、非归档，默认分支 `main`，AGPL-3.0。源码核验 commit [`69b6fd0`](https://github.com/QuantumNous/new-api/commit/69b6fd004ef6e0c797f743c9f1bd46fd31763fa1)，提交时间 2026-12-22。GitHub 最新 release 为 `v1.0.0-rc.53`，发布于 2026-12-17。
- 定位：自托管 AI 网关，OpenAI / Claude / Gemini 兼容，含模型路由、访问控制、用量与成本核算。
- 技术栈由源码确认：[`go.mod`](https://github.com/QuantumNous/new-api/blob/69b6fd004ef6e0c797f743c9f1bd46fd31763fa1/go.mod) 使用 Go 1.26.12、Gin、GORM 及 SQLite/MySQL/PostgreSQL/ClickHouse 驱动；[`web/package.json`](https://github.com/QuantumNous/new-api/blob/69b6fd004ef6e0c797f743c9f1bd46fd31763fa1/web/package.json) 使用 React 19、Rsbuild、TanStack、Tailwind 4。
- **源码核验**：[`router/relay-router.go`](https://github.com/QuantumNous/new-api/blob/69b6fd004ef6e0c797f743c9f1bd46fd31763fa1/router/relay-router.go) 注册 chat/completions、responses、messages、Gemini、embeddings、audio、rerank 与 Realtime WebSocket 等入口。[`service/channel_select.go`](https://github.com/QuantumNous/new-api/blob/69b6fd004ef6e0c797f743c9f1bd46fd31763fa1/service/channel_select.go) 的选择顺序包含固定频道、会话亲和与可用频道过滤。独立 Go module `relaykit` 覆盖四种协议转换，测试路径包括 `relaykit/relayconvert/golden_test.go` 的 `TestGoldenStreamConversionMatrix` 和 `boundary_test.go` 的 `TestRelaykitBoundary`。
- **值得借鉴**：把协议 DTO、双向转换、流式状态和转换边界抽成可独立测试的模块，并用 golden 流式矩阵锁定跨协议语义。
- **值得借鉴**：channel 维度同时支持优先级、权重、重试与 affinity，并用“分开的日志库”隔离高频写入。CLI2API 是单库单连接，不需要分开的库，但“写路径与聚合读路径物理隔离”的思路对 §3.7 的审计项仍然成立。
- **不适用**：多用户/分组/配额/支付/插件市场，属于商业网关形态。

### 1.2 Sub2API — `https://github.com/hopol/sub2api`

- 状态：公开、非归档，GitHub 标记为非 fork，LGPL-3.0，默认分支 `main`。源码核验 commit [`b07cc76`](https://github.com/hopol/sub2api/commit/b07cc76ec042ec1e4414935bfe3c91c228c40b50)，提交时间 2026-06-09。未发现公开 release/tag；仓库内版本文件为 `0.1.144`。源码 module 路径仍是 `github.com/Wei-Shaw/sub2api`，README 安装示例指向另一个 owner，因此治理和命名链存在不一致。
- 定位：把 AI 产品订阅额度分发给用户的网关平台。
- 技术栈由源码确认：[`backend/go.mod`](https://github.com/hopol/sub2api/blob/b07cc76ec042ec1e4414935bfe3c91c228c40b50/backend/go.mod) 使用 Go 1.26.4、Gin、Ent、PostgreSQL、Redis；[`frontend/package.json`](https://github.com/hopol/sub2api/blob/b07cc76ec042ec1e4414935bfe3c91c228c40b50/frontend/package.json) 使用 Vue 3、Vite 5、Tailwind 3。README 徽章显示的 Go 版本与 `go.mod` 不同。
- 功能：多账号（OAuth / API Key）、API Key 分发、token 级计费、粘性会话、按用户与按账号并发控制、请求/令牌限流、内置支付、管理台。
- **源码核验**：[`backend/internal/server/routes/gateway.go`](https://github.com/hopol/sub2api/blob/b07cc76ec042ec1e4414935bfe3c91c228c40b50/backend/internal/server/routes/gateway.go) 注册 Messages、Chat Completions、Responses、Codex Responses 与 Gemini 路由，并根据 API key group platform 选择处理器。`gateway_service.go` 的 `GenerateSessionHash` 对 metadata user ID、可缓存内容、上下文和 system/messages 摘要分层生成会话键；相关测试包括 `TestGenerateSessionHash_MetadataHasHighestPriority` 和 `TestShouldClearStickySession`。
- **值得借鉴**：把安全策略做成显式配置项而不是硬编码——`cors.allowed_origins`、`security.url_allowlist`（含 `allow_insecure_http`、`allow_private_hosts` 开关）、`security.response_headers`、`security.csp`、`server.trusted_proxies`。CLI2API 的同类能力散落在 `providers/custom/credential.go`、`providers/custom/usage_fetch_guard.go`、`server/middleware.go`，没有统一的“安全策略”入口。
- **值得借鉴**：README 明确写出反向代理会丢 `session_id` 这类下划线请求头，需要 `underscores_in_headers on`。这是真实的部署陷阱；CLI2API 依赖 `Session-Id` / `Thread-Id` 做会话粘性，同样会在 nginx 后面失效。
- **不适用**：支付、Redis、PostgreSQL、多租户计费。

### 1.3 CLIProxyAPI — `https://github.com/router-for-me/CLIProxyAPI`

- 状态：公开、非归档，MIT，默认分支 `main`。源码核验 commit [`49290bd`](https://github.com/router-for-me/CLIProxyAPI/commit/49290bdec9e0eb8fb5b0f7c37300e1de2c404daa)，提交时间 2026-12-22；GitHub 最新 release 为 `v8.1.36`，发布于 2026-12-22。**这是与本项目形态最接近的项目**。
- 定位：把 Antigravity / ChatGPT Codex / Claude Code / Grok Build / Muse Code / Devin 等 CLI 订阅包装成 OpenAI / Gemini / Claude / Codex 兼容 API。
- **源码核验**：`sdk/cliproxy/auth/scheduler.go` 定义 round-robin、fill-first、weighted-round-robin、priority 与账号状态过滤；`conductor_cooldown.go` 区分 transient、Retry-After、quota cooldown；`quota_signals.go` 收集经过清洗且有界的被动 quota header。测试 `TestSessionAffinityRepeatsTransientAntigravityFailover`、`TestBuiltInSelectorCooldownErrorPreservesRouteModel` 固定粘性和冷却语义。
- 管理接口契约见 [`docs/management-api-v8.md`](https://github.com/router-for-me/CLIProxyAPI/blob/49290bdec9e0eb8fb5b0f7c37300e1de2c404daa/docs/management-api-v8.md)，涉及 `/v8/management`、ETag、`If-Match`、412 与 409。旧 `/v0/management` 的退役计划以当前文档为准。
- **值得借鉴**：明确的 Management API 版本化与退役时间表。CLI2API 的 `/api/*` 没有版本前缀，任何破坏性改动都缺少迁移窗口。
- **值得借鉴**：自 v6.10 起把“内置用量统计”从核心剥离，交给独立服务（CPA Usage Keeper / CPA-Manager-Plus / Oh-My-CPA）。这与 CLI2API 的“把可观测放到控制台、把数据面留给网关”的判断一致；也说明单进程内做重型统计不是必选项。
- **值得借鉴**：生态工具普遍展示**按账号的配额窗口**（5h / 7d / 重置时间）与“按最接近重置的账号优先调度”（`cliproxy-rs` 的 `soonest-reset`）。CLI2API 已有 per-account quota 快照与 FEFO；R14 已把 provider 真实上报的窗口 reset 时间接入保守 tie-break，无信号时保持原行为。
- **值得借鉴**：将 scheduler、冷却类型、quota 信号与 affinity policy 分开测试；失败后的会话重绑可显式配置，携带账号 HOME 或 provider 项目资源的请求可以禁止跨 provider fallback。
- **不适用**：Go SDK 对外发布、CLI 登录矩阵继续扩张。

### 1.4 Bifrost — `https://github.com/maximhq/bifrost`

- 状态：公开、非归档，Apache-2.0，默认分支 `dev`。源码核验 commit [`edf42aa`](https://github.com/maximhq/bifrost/commit/edf42aa294f4fda43ac0eae5390d822ade77c561)，提交时间 2026-12-22。GitHub 最新 release `ent-v2.9.2-base` 发布于 2026-12-18，target 为 `main`，属于 enterprise base。
- 定位：高性能 AI 网关（LLM / MCP / agent），宣称在 5k RPS 下增加 11 µs 开销、100% 成功率。
- 技术栈：Go；Apache 2.0；目录为 `core/`（providers / schemas / bifrost.go）、`framework/`（configstore / logstore / vectorstore）、`transports/bifrost-http`、`plugins/`（governance / logging / semanticcache / telemetry / mocker）、`ui/`。
- **源码核验**：[`transports/bifrost-http/integrations/router.go`](https://github.com/maximhq/bifrost/blob/edf42aa294f4fda43ac0eae5390d822ade77c561/transports/bifrost-http/integrations/router.go) 采用统一 `GenericRouter` 解析、规范化、调用 core、转换响应与 SSE。[`framework/configstore/modelrouterrouting.go`](https://github.com/maximhq/bifrost/blob/edf42aa294f4fda43ac0eae5390d822ade77c561/framework/configstore/modelrouterrouting.go) 按 scope 和 priority 应用模型路由，支持 CEL、classifier target 和 chaining；`plugins/governance` 提供负载均衡实现。
- **值得借鉴**：插件化的可观测与治理边界——`framework/logstore` 与 `store` 解耦，`plugins/telemetry` 独立。CLI2API 的 `logs` 包已经接近这种形态。
- **流式测试证据**：`core/streamfallback_test.go` 覆盖首段内容前错误可 fallback、已输出内容后错误不 fallback、取消后停止后续 fallback。这些是源码测试用例，本轮未执行竞品测试。
- **值得借鉴**：把“发布基准”写进 README 并附方法（本仓库的 `docs/DEVELOPMENT.md` + `docs/PERF.md` 同样是这种态度，应继续保持）。
- **不适用**：语义缓存、虚拟密钥、预算与团队治理、MCP 网关、集群模式。
- 注意：其性能数字是**厂商自述**，未在本轮独立复现，不应作为对照基线。

### 1.5 One API — `https://github.com/songquanpeng/one-api`

- 状态：公开、非归档，MIT，默认分支 `main`。源码核验 commit [`8df4a26`](https://github.com/songquanpeng/one-api/commit/8df4a2670b98266bd287c698243fff327d9748cf)，提交时间 2025-02-21；最新 release `v0.6.10` 发布于 2025-02-02，主线维护时间明显早于本次核验日期。
- **源码核验**：[`router/relay.go`](https://github.com/songquanpeng/one-api/blob/8df4a2670b98266bd287c698243fff327d9748cf/router/relay.go) 注册 OpenAI-compatible models/chat/completions/completions/embeddings/images/audio/moderations 等路由；该 commit 的路由表未出现 `/v1/messages` 或 `/v1/responses`。[`middleware/distributor.go`](https://github.com/songquanpeng/one-api/blob/8df4a2670b98266bd287c698243fff327d9748cf/middleware/distributor.go) 使用 `CacheGetRandomSatisfiedChannel` 选渠道，`relay/adaptor/interface.go` 定义统一上游适配接口。`relay/adaptor_test.go` 的 `TestGetAdaptor` 遍历 `apitype` 并检查 adapter 注册完整性。
- **适合 CLI2API 的借鉴**：为所有注册 provider 类型增加注册表完整性测试，确保新增类型不会漏接 adapter。
- **不适用原因**：渠道、用户分组、额度与二次分发的多租户模型超出个人账号路由范围。

### 1.6 LiteLLM — `https://github.com/BerriAI/litellm`

- 状态：公开、非 fork、持续提交；2026-12-23 核验 HEAD [`a9a00d9`](https://github.com/BerriAI/litellm/commit/a9a00d9bffd86f454cfab10313cc2cfe37bb0116)，最新 release 为 `v1.115.0`（2026-12-22）。
- **源码核验**：`litellm/router_utils/cooldown_handlers.py` 覆盖失败计数和 deployment cooldown；`fallback_event_handlers.py` 处理 fallback 顺序与重复尝试；`pre_call_checks/deployment_affinity_check.py` 实现 session/user affinity。测试路径 `tests/unit/test_router/core/test_retries_cooldowns.py` 覆盖 deployment cooling 和 Retry-After 选择；`test_selection_characterization_session_repin.py` 覆盖 failover 后 session rebind。
- **值得借鉴**：把失败分类、冷却来源优先级、fallback 去重和 session rebind policy 分开测试。带文件、batch 或账号环境的请求可以明确限制跨 provider fallback。
- **不适用**：虚拟 key、商业预算、Rust core、Redis 多 worker 和大型 provider 适配层超出个人单进程网关范围。README 的性能数字未独立复现。

### 1.7 Helicone AI Gateway — `https://github.com/Helicone/ai-gateway`

- 状态：公开、非 fork、未归档。源码核验 HEAD [`9649b27`](https://github.com/Helicone/ai-gateway/commit/9649b27bdc9fb0907d359e899894102a15f3a085) 于 2025-11-21 更新许可证；GitHub API 当前无 latest release，最近可见 prerelease 为 `v0.2.0-beta.30`（2025-07-21）。
- **源码核验**：`ai-gateway/src/router/strategy.rs` 实现 provider/model weighted 和 latency 路由；`src/discover/monitor/health/provider.rs` 管理 provider 健康摘除/恢复；`src/config/retry.rs` 与 `src/utils/retry.rs` 实现 Retry 策略。集成测试 `tests/load_balance.rs`、`tests/health_check.rs` 与 `tests/retries.rs` 覆盖相关功能。
- 仓库根 `LICENSE` 为 GPL-3.0，README 仍写 Apache-2.0，许可表述存在漂移；代码更新活动也明显少于本报告其余活跃项目。
- **值得借鉴**：健康状态应直接改变候选集合，并用状态迁移测试覆盖摘除和恢复。
- **不适用**：GPL-3.0 许可边界、Redis/S3、Rust/Tower 重构、response cache 与多租户治理不适合直接引入。README 的延迟数字未复测。

### 1.8 Agent Router — `https://github.com/theagentrouter/agent-router`

- 状态：公开、非 fork、未归档。2026-12-23 核验 HEAD [`82b909c`](https://github.com/theagentrouter/agent-router/commit/82b909cf4f416a9afac0795a52ca75b7d5cb44a7)，最新 release `v1.3.0`（2026-11-18）。README 说明其迁移自 Envoy AI Gateway 并改用当前仓库名。
- **源码核验**：`api/v1beta1/ai_gateway_route.go` 定义 token cost、model match、backend weight 和 fallback 配置；`internal/extensionserver/quota_ratelimit.go` 配置 quota filter；`internal/backendauth/credential_override.go` 验证可信凭据覆盖并在代理前清除不可信来源 header。E2E `tests/e2e/backend_quota_failover_test.go` 覆盖优先选有额度后端、耗尽后切换，以及全部耗尽返回 429。
- **值得借鉴**：额度耗尽只 failover 到仍有额度的候选；所有候选均耗尽时返回稳定 429，并验证凭据来源边界。
- **不适用**：Envoy ext_proc、Kubernetes CRD、Redis RLS、控制面/数据面拆分不适合本项目的单进程 SQLite 架构。

### 1.9 WorkBuddy2API

- 无法确认唯一官方仓库，旧链接 `Sliverkiss/workbuddy2api` 当前返回 404。早期记录的 GitHub 搜索结果数量没有保存可复现的完整查询和响应快照，因此不作为可靠的项目数量结论。
- 深入检查的代表实现包括 [ckldy/workbuddy2api](https://github.com/ckldy/workbuddy2api)、[HanawaBanana/workbuddy2api](https://github.com/HanawaBanana/workbuddy2api)、[hawklithm/workbuddy2api](https://github.com/hawklithm/workbuddy2api)、[3304711297/workbuddy2api](https://github.com/3304711297/workbuddy2api)、[Zhengyuuuui/workbuddy2api](https://github.com/Zhengyuuuui/workbuddy2api)、[DistPub/workbuddy2api](https://github.com/DistPub/workbuddy2api) 和 [Tom6814/WorkBuddy2API](https://github.com/Tom6814/WorkBuddy2API)。`ckldy` 提交作者与失效原仓库 owner 重合，`HanawaBanana` README 自称历史延续副本，仍不足以证明唯一官方治理身份。
- **源码与测试核验**：`hawklithm` 的 `session_routing.py`、`provider_health.py` 及 `test_session_bindings_survive_restart_and_quota_switch`、`test_failover_observes_stream_quota_without_replay` 覆盖会话、health 与流式切换；`ckldy` 的 `internal/pool/pool_test.go` 覆盖 credits 排序/cooldown，`internal/server/handler_test.go` 覆盖 hard-credit failover；`Zhengyuuuui` 的 account pool 测试覆盖 affinity、round-robin 和 rate-limit rotation。
- **可借鉴**：积分排序、hard/soft/model-level cooldown、anti-thundering-herd、签到后恢复以及流式 quota failover 的测试模式。
- **不适用**：不因 fork/star 数认定官方身份；不移植未经审计的设备指纹、反封禁或凭据处理代码。代表仓库的源码结论不外推至全部同名项目。

### 1.10 Croxy2API

- 2026-12-23 GitHub repository search 对 `fork:false`、`fork:true` 和 `fork:only` 的精确仓库名检索均未发现匹配结果。当前没有可核实的仓库地址、commit、源码路径、测试或维护状态。
- 该结果不能排除项目已删除、转私有或只在 GitHub 外发布。此次没有据此断言项目从未存在，也没有继续扩展到论坛或镜像站搜索。

## 2. 横向对比（仅基于本轮核验部分）

| 项目 | 网关形态 | 本轮源码核验的调度/协议重点 | CLI2API 可借鉴点 | 不适用边界 |
|---|---|---|---|---|
| New API | Go 多租户 AI 网关 | 统一多协议入口、独立 RelayKit、固定频道/亲和/可用频道选择 | 协议转换独立模块与 golden 流式矩阵 | 支付、用户分组、计费和插件市场 |
| Sub2API | 订阅额度分发平台 | 按 API key group 分派协议，稳定 session hash | 亲和失效与重新绑定生命周期 | PostgreSQL、Redis、支付与拼车计费 |
| CLIProxyAPI | 个人/团队 CLI 订阅转 API | priority、权重、cooldown、quota signal、session rebind | 失败分类和 affinity 重绑矩阵，最接近本项目形态 | 广泛 OAuth/CLI 矩阵和 native plugin ABI |
| Bifrost | 企业 AI/MCP 网关 | GenericRouter、多 scope 路由、流式首段前后 fallback 状态机 | 已输出内容后禁止拼接其他上游 | virtual key、团队治理、集群和语义缓存 |
| One API | 渠道聚合网关 | satisfied-channel 选择、统一 adapter 接口 | provider 注册完整性测试 | 旧的 channel/group 多租户模型 |
| LiteLLM | 大型统一 provider gateway | deployment cooldown、fallback 去重、affinity 和 rebind policy | Retry-After 优先级、带资源请求限制跨 provider fallback | Redis worker、计费、虚拟 key 与庞大 provider 面 |
| Helicone AI Gateway | Rust AI Gateway | latency/weighted strategy、health membership、retry policy | health 状态与候选集合联动 | GPL-3.0、Rust/Redis/S3 栈和商业观测平台 |
| Agent Router | Envoy/Kubernetes AI route | backend token quota、quota-aware failover、trusted credential override | 全额度耗尽稳定返回 429，凭据来源边界 | CRD、Envoy ext_proc、Redis RLS、分离控制面 |
| CLI2API（现状） | 单用户个人账号网关 | Go + React + HeroUI、SQLite WAL、Pool + sticky + FEFO + cooldown | 以真实 provider 事实修复账号路由 | 不需要计费、Redis、多租户和集群 |

## 3. 对本项目的具体结论

1. **协议转换应当是一层，并由 golden 与能力矩阵锁定语义。** CLI2API 的 R11 已复用 Responses/Messages 解析结果和工具元数据，R16 已移除转换流对完整回复的无条件缓存。剩余优化以 `docs/refactoring-plan.md` 和当前基准为准。原生 body 仍需保持 provider identity prepare 所需的逐字节透传。
2. **安全策略需要单一入口。** CLI2API 的 R12 已在 `internal/core/policy` 汇总 SSRF、请求体上限、CORS 和 UI 安全头策略。新增调用点仍须经过共享规则。
3. **管理 API 版本化。** CLI2API 已提供 `/api/v1/*` 与 `X-CLI2API-API-Version: 1`，旧 `/api/*` 保持兼容窗口，见 R13。
4. **配额窗口是调度的一等公民。** CLI2API 的 R14 已在同一 provider family 的已知剩余额度相等、且所有候选均有未来 reset time 时用最早 reset 打破 FEFO 平局。没有上游 reset 信号时保持原排序。
5. **不要为了对标而引入 Redis / 独立日志库 / 多租户。** SQLite 读写现已分离连接，读池为只读。2026-12-21 的生产资源样本属于历史快照，不能单独证明当前负载下的存储瓶颈，新增基础设施仍需对应压力数据。
6. **区分代理下划线规则与 CLI2API 的会话头。** `underscores_in_headers` 适用于含下划线的 HTTP header 名。CLI2API 的 `Session-Id` / `Thread-Id` 使用连字符，不受该开关影响；部署代理时应核对实际 header 转发规则，而不是要求设置该选项。
7. **把 cooldown、Retry-After、fallback 与 affinity rebind 当作一套路由契约测试。** LiteLLM 与 CLIProxyAPI 都按失败类别管理冷却并测试 failover 后重绑。CLI2API 已区分模型级/账号级冷却，本轮新增的 scope/并发测试继续锁定 provider 与 region 边界。
8. **额度必须参与候选过滤，全部候选耗尽时保持确定性错误。** Agent Router 的 E2E 测试把有额度优先、耗尽后切换和全耗尽 429 放进一个场景。CLI2API 应继续用 provider 提供的真实额度来过滤，不能靠无上游事实的预算推断。
9. **健康状态变化应直接影响可选账号集合。** Helicone 与 Bifrost 的源码分别测试 health membership、stream fallback 边界；CLI2API 的 in-process Probe 恢复应维持有界、可取消，并确保旧结果不能覆盖更新状态。
10. **注册表边界适合做成机械守卫。** One API 的 adapter 遍历测试和 New API 的 protocol golden tests 可作为测试形态参考；具体接口仍按 CLI2API `ProviderSpec`/adapter 约束实现。

## 4. 本轮实测状态（2026-12-26）

本轮**没有运行任何竞品**，上面各节的结论仍是 2026-12-23 的源码核验结果，不含实测数字。已经落地的是本项目自身的可复现基线：

- 测量口径、账号与并发矩阵、指标定义和时钟限制见 [`docs/PERF.md`](PERF.md)。
- CLI2API 的端到端网关基线（同机、进程内模拟上游、网关自身耗时）已记录在该文档，账号数 1/4/8、并发 1/4/16、五种工作负载。
- 竞品对照只有在同一台主机、同一模拟上游行为、锁定版本与配置，并且只比较双方都支持的能力时才有意义；厂商自述数字（例如 Bifrost 的 5k RPS 开销）不作为对照基线。

待测项（需要另行授权的环境）：四个对标项目的同机实测、真实账号的协议验收、生产环境的升级与回滚演练。模拟通过不等于上线通过。

## 5. 上下文窗口与输出上限策略对比（2026-12-28）

本节回答一个具体决策问题：网关应当**直接采用各供应商声明的最大上下文与最大输入/输出窗口**，还是做**自适应窗口推算**。结论是采用声明最大值，不做自适应。以下为源码核验依据。

### 5.1 逐个核验

| 项目 | 是否按模型声明上限 | 声明来源 | 客户端 max_tokens 超限时 |
|---|---|---|---|
| LiteLLM | 是 | 静态模型目录 `litellm.model_cost`（[`model_cost_table.py`](https://github.com/BerriAI/litellm/blob/main/litellm/litellm_core_utils/model_cost_table.py)），含 `max_input_tokens` / `max_output_tokens` | 收敛，不拒绝 |
| CLIProxyAPI | 是 | 静态模型目录，逐模型校验 [`sdk/cliproxy/modelcatalog/codex.go`](https://github.com/router-for-me/CLIProxyAPI/blob/main/sdk/cliproxy/modelcatalog/codex.go) | 不收敛，仅改写字段名 |
| New API | 本轮未核验 | `max_tokens` 出现在 `relay/channel/*/dto.go` 等 91 处，以 DTO 透传字段为主 | 未核验，不作结论 |

**LiteLLM**：[`get_modified_max_tokens`](https://github.com/BerriAI/litellm/blob/main/litellm/litellm_core_utils/token_counter.py) 的注释写明它按“输入大小”和“模型最大输出”两项调整用户值。三个可核验行为：目录未声明输出上限时原样返回用户值，不编造上限；`max_input_tokens == max_output_tokens`（输入输出共用一个窗口）时按实际输入量下调 `max_tokens`；输入本身已超出窗口时不做任何修改，让调用按上游规则失败。

**CLIProxyAPI**：[`validateCodexClientModel`](https://github.com/router-for-me/CLIProxyAPI/blob/main/sdk/cliproxy/modelcatalog/codex.go) 要求每个模型的 `context_window` 与 `max_context_window` 都是正整数，并拒绝 `context_window > max_context_window`。即默认档与最大档都由目录声明并在解析期校验。但 [`openai_compat_max_tokens.go`](https://github.com/router-for-me/CLIProxyAPI/blob/main/internal/runtime/executor/helps/openai_compat_max_tokens.go) 只按运营配置在 `max_tokens` 与 `max_completion_tokens` 之间改写字段名，不对取值做任何收敛。

### 5.2 结论

1. **成熟项目都使用静态声明目录，没有一个做自适应窗口推算。** 声明值来自上游目录或运营配置，解析期即可校验。
2. **采用声明最大值，不做自适应。** 自适应推算需要网关在没有上游事实的情况下猜测窗口，属于本项目明确禁止的“编造未声明能力”。
3. **超限应收敛而不是拒绝。** LiteLLM 收敛用户值；上游本身会拒绝越界请求，网关提前收敛可以避免一次必然失败的往返。
4. **目录未声明时不得编造上限。** LiteLLM 在上限未知时原样透传。本项目 `custom` 供应商同样不声明任何窗口，保持透传。
5. **与 LiteLLM 的有意差异：不做输入感知下调。** LiteLLM 在输入输出共用窗口时会先对输入做 token 计数再压缩 `max_tokens`。本项目不做这一步，原因是每个请求都要付出分词开销与延迟，而越界请求本来就会被上游拒绝，网关不应声称自己能度量一个它无法度量的窗口。

### 5.3 本项目落地状态

`/v1/models` 公布每个模型声明的最大上下文窗口、输入上限与输出上限；出站请求把客户端 `max_tokens` 收敛到声明上限，协议强制要求 `max_tokens` 的供应商保留协议默认值并同样受声明上限约束；原生 chat 转发路径与类型化构造路径执行同一套上限；聚合（failover）模型取各成员上限的安全交集；`custom` 与 Codex 等未声明上限的路径保持透传或按上游要求剥离字段，不编造上限。
