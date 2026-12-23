---
id: cli2api-competitor-research
title: Competitor research
scope: [architecture, providers, routing, storage, security, frontend]
status: canonical
read-when: 需要在“自己实现还是复用成熟方案”之间做判断时
summary: 本轮实际核验过的开源 AI 网关及其可借鉴/不可照搬的设计；标注每个结论的核查深度。
related: [docs/architecture.md, docs/audit-report.md, docs/refactoring-plan.md]
last-updated: 2026-12-23
---

# 竞品与开源项目研究（2026-12-23）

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

- 2026-12-23 GitHub 精确名称检索返回 51 个非 fork 仓库、563 个 fork。无法确认唯一官方仓库，旧链接 `Sliverkiss/workbuddy2api` 当前返回 404。搜索数量是当日 GitHub 索引快照，未逐个审查 614 个结果。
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

1. **协议转换应当是一层，而不是散在 handler 里的分支。** New API 的 RelayKit 证明这层可以独立编译与测试。CLI2API 已经有 `internal/translate` 与 `internal/core/codec`，本轮审计发现的问题是同一份 body 在不同层被反复解析（见 `docs/audit-report.md` §3.2/§3.3），根因正是“解析入口分散”。下一步应把“一次解析、多次复用”作为该层的契约。
2. **安全策略需要单一入口。** Sub2API 把 CORS / URL allowlist / CSP / trusted proxies 做成显式配置。CLI2API 的实现质量不低（`custom` 的 SSRF 防护会拒绝元数据域名与 link-local 字面量，usage 脚本在 goja 沙箱里跑），但分散在多处，难以整体检视。
3. **管理 API 版本化。** CLIProxyAPI 给 `/v0` → `/v8` 的退役窗口。CLI2API 的 `/api/*` 若要做破坏性改动，应显式引入版本或至少记录变更契约。
4. **配额窗口是调度的一等公民。** 生态普遍展示 5h/7d 窗口与重置时间；CLI2API 已有 per-account quota 与 FEFO，但“窗口何时重置”的预测缺失，导致 FEFO 只能按剩余量排序。
5. **不要为了对标而引入 Redis / 独立日志库 / 多租户。** 生产实测 80 MiB RSS、7.7% CPU、49k 请求/26 天，单连接 SQLite 已足够。性能瓶颈不在存储层。
6. **`underscores_in_headers` 是必须写进部署文档的坑。** 反向代理默认丢弃下划线请求头，CLI2API 的 `Session-Id` / `Thread-Id` 粘性会静默失效，退化成按内容指纹绑定。
7. **把 cooldown、Retry-After、fallback 与 affinity rebind 当作一套路由契约测试。** LiteLLM 与 CLIProxyAPI 都按失败类别管理冷却并测试 failover 后重绑。CLI2API 已区分模型级/账号级冷却，本轮新增的 scope/并发测试继续锁定 provider 与 region 边界。
8. **额度必须参与候选过滤，全部候选耗尽时保持确定性错误。** Agent Router 的 E2E 测试把有额度优先、耗尽后切换和全耗尽 429 放进一个场景。CLI2API 应继续用 provider 提供的真实额度来过滤，不能靠无上游事实的预算推断。
9. **健康状态变化应直接影响可选账号集合。** Helicone 与 Bifrost 的源码分别测试 health membership、stream fallback 边界；CLI2API 的 in-process Probe 恢复应维持有界、可取消，并确保旧结果不能覆盖更新状态。
10. **注册表边界适合做成机械守卫。** One API 的 adapter 遍历测试和 New API 的 protocol golden tests 可作为测试形态参考；具体接口仍按 CLI2API `ProviderSpec`/adapter 约束实现。
