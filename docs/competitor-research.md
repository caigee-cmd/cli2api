---
id: cli2api-competitor-research
title: Competitor research
scope: [architecture, providers, routing, storage, security, frontend]
status: canonical
read-when: 需要在“自己实现还是复用成熟方案”之间做判断时
summary: 本轮实际核验过的开源 AI 网关及其可借鉴/不可照搬的设计；标注每个结论的核查深度。
related: [docs/architecture.md, docs/audit-report.md, docs/refactoring-plan.md]
last-updated: 2026-12-21
---

# 竞品与开源项目研究（2026-12-21）

## 0. 核查深度说明

本文只写本轮真正核验过的内容。深度分三档：

- **README/仓库页核验**：打开仓库页面并阅读项目描述、功能清单、目录结构与部署说明。不声称读过其源码。
- **源码核验**：读过仓库代码。本轮**没有**对任何竞品做源码级核验。
- **未核验**：仅凭名称无法确认，或本轮未打开。

CLI2API 与这些项目的关系不是“追赶功能”，而是“个人单用户网关”。凡是需要多租户、计费、Redis 集群的设计，这里都视为**不适用**。

## 1. 逐个核验结果

### 1.1 New API — `https://github.com/QuantumNous/new-api`

- 状态：存在且活跃。深度：README/仓库页核验。
- 定位：自托管 AI 网关，OpenAI / Claude / Gemini 兼容，含模型路由、访问控制、用量与成本核算。
- 技术栈：Go + Gin；控制台 React 19 / TypeScript / Rsbuild / TanStack / Tailwind 4；主库 SQLite / MySQL / PostgreSQL；可选独立日志库（含 ClickHouse）；可选 Redis 用于共享限流。
- 结构：`router/ middleware/ controller/`（HTTP）、`relay/`（上游适配与路由）、`service/ model/`（业务与持久化）、`relaykit/`（**可独立构建的 Go module**，负责四种文本协议之间的请求/响应/流式转换）、`plugins/tasks`（JS 任务插件）、`web/`、`electron/`。
- 协议面：chat/completions、responses、messages、`/v1beta` Gemini、embeddings、rerank、images、audio、realtime WebSocket、任务插件路由。
- **值得借鉴**：把协议转换单独抽成一个可独立编译、可独立测试的模块（RelayKit）。CLI2API 的对应物是 `internal/translate` + `internal/core/codec`，但两者与 `gateway`、`executor` 的边界仍偶有渗透；把“纯协议转换”收敛为一层是合理的长期方向。
- **值得借鉴**：channel 维度同时支持优先级、权重、重试与 affinity，并用“分开的日志库”隔离高频写入。CLI2API 是单库单连接，不需要分开的库，但“写路径与聚合读路径物理隔离”的思路对 §3.7 的审计项仍然成立。
- **不适用**：多用户/分组/配额/支付/插件市场，属于商业网关形态。

### 1.2 Sub2API — `https://github.com/hopol/sub2api`

- 状态：存在且活跃（另见互不隶属的演示站与第三方部署声明）。深度：README/仓库页核验。
- 定位：把 AI 产品订阅额度分发给用户的网关平台。
- 技术栈：Go 1.25 + Gin + Ent；Vue 3 + Vite + Tailwind；PostgreSQL 15+；Redis 7+。
- 功能：多账号（OAuth / API Key）、API Key 分发、token 级计费、粘性会话、按用户与按账号并发控制、请求/令牌限流、内置支付、管理台。
- **值得借鉴**：把安全策略做成显式配置项而不是硬编码——`cors.allowed_origins`、`security.url_allowlist`（含 `allow_insecure_http`、`allow_private_hosts` 开关）、`security.response_headers`、`security.csp`、`server.trusted_proxies`。CLI2API 的同类能力散落在 `providers/custom/credential.go`、`providers/custom/usage_fetch_guard.go`、`server/middleware.go`，没有统一的“安全策略”入口。
- **值得借鉴**：README 明确写出反向代理会丢 `session_id` 这类下划线请求头，需要 `underscores_in_headers on`。这是真实的部署陷阱；CLI2API 依赖 `Session-Id` / `Thread-Id` 做会话粘性，同样会在 nginx 后面失效。
- **不适用**：支付、Redis、PostgreSQL、多租户计费。

### 1.3 CLIProxyAPI — `https://github.com/router-for-me/CLIProxyAPI`

- 状态：存在且活跃。深度：README/仓库页核验。**这是与本项目形态最接近的项目**。
- 定位：把 Antigravity / ChatGPT Codex / Claude Code / Grok Build / Muse Code / Devin 等 CLI 订阅包装成 OpenAI / Gemini / Claude / Codex 兼容 API。
- 技术栈：Go；MIT。
- 能力：流式与非流式、WebSocket；function calling；多模态输入；多账号轮询（Gemini / OpenAI / Claude / Grok）；多套 CLI 登录流程；可嵌入的 Go SDK；Management API（`/v0/management` 计划 2027-01-01 退役，改用 `/v8/management`）。
- **值得借鉴**：明确的 Management API 版本化与退役时间表。CLI2API 的 `/api/*` 没有版本前缀，任何破坏性改动都缺少迁移窗口。
- **值得借鉴**：自 v6.10 起把“内置用量统计”从核心剥离，交给独立服务（CPA Usage Keeper / CPA-Manager-Plus / Oh-My-CPA）。这与 CLI2API 的“把可观测放到控制台、把数据面留给网关”的判断一致；也说明单进程内做重型统计不是必选项。
- **值得借鉴**：生态工具普遍展示**按账号的配额窗口**（5h / 7d / 重置时间）与“按最接近重置的账号优先调度”（`cliproxy-rs` 的 `soonest-reset`）。CLI2API 已有 per-account quota 快照与 FEFO；R14 已把 provider 真实上报的窗口 reset 时间接入保守 tie-break，无信号时保持原行为。
- **不适用**：Go SDK 对外发布、CLI 登录矩阵继续扩张。

### 1.4 Bifrost — `https://github.com/maximhq/bifrost`

- 状态：存在且活跃。深度：README/仓库页核验。
- 定位：高性能 AI 网关（LLM / MCP / agent），宣称在 5k RPS 下增加 11 µs 开销、100% 成功率。
- 技术栈：Go；Apache 2.0；目录为 `core/`（providers / schemas / bifrost.go）、`framework/`（configstore / logstore / vectorstore）、`transports/bifrost-http`、`plugins/`（governance / logging / semanticcache / telemetry / mocker）、`ui/`。
- **值得借鉴**：插件化的可观测与治理边界——`framework/logstore` 与 `store` 解耦，`plugins/telemetry` 独立。CLI2API 的 `logs` 包已经接近这种形态。
- **值得借鉴**：把“发布基准”写进 README 并附方法（本仓库的 `docs/DEVELOPMENT.md` + `docs/PERF.md` 同样是这种态度，应继续保持）。
- **不适用**：语义缓存、虚拟密钥、预算与团队治理、MCP 网关、集群模式。
- 注意：其性能数字是**厂商自述**，未在本轮独立复现，不应作为对照基线。

### 1.5 One API — `https://github.com/songquanpeng/one-api`

- 状态：存在；New API 在其 README 的 “Upstream Projects” 中明确标注为本项目的原始基础（MIT）。
- 深度：**未在本轮单独打开**，仅通过 New API 的引用确认存在与渊源。
- 结论：作为“渠道 + 令牌 + 额度”模型的源头，其设计已被 New API 覆盖；对 CLI2API 没有增量可借鉴点。

### 1.6 WorkBuddy2API

- 状态：**无法确认唯一官方仓库**。检索到多个互不隶属的实现：
  - `hawklithm/workbuddy2api` — “local multi-provider LLM proxy with OpenAI, Anthropic, and Responses-compatible APIs, account routing, usage tracking, and check-ins”。
  - `Tom6814/WorkBuddy2API` — “WorkBuddy / CodeBuddy 的逆向 API 项目，支持 Docker 部署”。
  - `ErfanBagheri404/WorkBuddy2API` — “OpenAI-compatible proxy for WorkBuddy AI”。
  - 另有第三方面板 `linguo2625469/workbuddy2api-panel`。
- 结论：不引用任何单一仓库的“事实”。其功能描述（多 provider、账号路由、用量、签到）与 CLI2API 的 WorkBuddy 接入面重合，但本轮没有源码级证据，因此不作为设计依据。

### 1.7 Croxy2API

- 状态：**未能核实**。多组关键词检索（中英文、含 “github”、“API 代理”）均未返回同名项目；返回结果是无关的翻译工具、论坛帖与其它 `*2api` 项目。
- 结论：视为不存在或未公开，不做任何借鉴性描述。

### 1.8 本轮未核验

`https://github.com/BerriAI/litellm`、`https://github.com/Helicone/ai-gateway`、`https://github.com/theagentrouter/agent-router` 本轮**没有打开**，不作结论。三者均为公开项目；如需引用需另行核验，不能凭印象引用其架构或性能。

## 2. 横向对比（仅基于本轮核验部分）

| 维度 | New API | Sub2API | CLIProxyAPI | Bifrost | CLI2API（现状） |
|---|---|---|---|---|---|
| 形态 | 商业级多租户网关 | 订阅额度分发平台 | CLI 订阅转 API | 高性能企业网关 | 个人单用户网关 |
| 语言/栈 | Go + Gin + React 19 | Go + Gin + Ent + Vue 3 | Go | Go | Go + React 19 + HeroUI |
| 主存储 | SQLite/MySQL/PG + 可选日志库 | PostgreSQL + Redis | 本地文件/SQLite | 可插拔 logstore | SQLite（WAL，单连接） |
| 协议转换 | 独立 RelayKit module | 内置 | 内置 | core/schemas | `translate` + `core/codec` |
| 账号调度 | 渠道权重/优先级/affinity | 粘性会话 + 并发控制 | 轮询 + 生态侧配额窗口 | 权重 + failover | 池 + 粘性 + FEFO + 冷却 |
| 管理面 | Web + 插件市场 | Web + 支付 | Management API（版本化） | Web + Prometheus | 控制台 `/api/*` |
| 明确不需要 | — | — | — | — | 计费、Redis、多租户、集群 |

## 3. 对本项目的具体结论

1. **协议转换应当是一层，而不是散在 handler 里的分支。** New API 的 RelayKit 证明这层可以独立编译与测试。CLI2API 已经有 `internal/translate` 与 `internal/core/codec`，本轮审计发现的问题是同一份 body 在不同层被反复解析（见 `docs/audit-report.md` §3.2/§3.3），根因正是“解析入口分散”。下一步应把“一次解析、多次复用”作为该层的契约。
2. **安全策略需要单一入口。** Sub2API 把 CORS / URL allowlist / CSP / trusted proxies 做成显式配置。CLI2API 的实现质量不低（`custom` 的 SSRF 防护会拒绝元数据域名与 link-local 字面量，usage 脚本在 goja 沙箱里跑），但分散在多处，难以整体检视。
3. **管理 API 版本化。** CLIProxyAPI 给 `/v0` → `/v8` 的退役窗口。CLI2API 的 `/api/*` 若要做破坏性改动，应显式引入版本或至少记录变更契约。
4. **配额窗口是调度的一等公民。** 生态普遍展示 5h/7d 窗口与重置时间；CLI2API 已有 per-account quota 与 FEFO，但“窗口何时重置”的预测缺失，导致 FEFO 只能按剩余量排序。
5. **不要为了对标而引入 Redis / 独立日志库 / 多租户。** 生产实测 80 MiB RSS、7.7% CPU、49k 请求/26 天，单连接 SQLite 已足够。性能瓶颈不在存储层。
6. **`underscores_in_headers` 是必须写进部署文档的坑。** 反向代理默认丢弃下划线请求头，CLI2API 的 `Session-Id` / `Thread-Id` 粘性会静默失效，退化成按内容指纹绑定。
