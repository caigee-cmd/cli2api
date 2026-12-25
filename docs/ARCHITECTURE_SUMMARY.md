---
id: cli2api-architecture-summary
title: CLI2API Architecture Summary
scope: [backend, runtime, providers, routing, console]
status: canonical
read-when: 需要快速理解后端分层、请求路径、运行时和 provider 扩展边界时
summary: 面向贡献者和 AI 的精简架构摘要；详细协议、里程碑和本地运维资料不在本文维护。
related: [AGENTS.md, CONTRIBUTING.md, docs/DESIGN.md, docs/REFACTORING.md, docs/NATIVE_PROTOCOL_REQUESTS.md]
last-updated: 2026-12-19
---

# CLI2API 架构摘要

本文是给贡献者和 AI 使用的快速入口，不替代代码、测试和本地详细资料。
行为以当前代码和测试为准；包边界以 `AGENTS.md` 与 `docs/REFACTORING.md` 为准。

## 产品边界

CLI2API 是一个面向个人部署的 Go + Node 网关：

- 对外提供 OpenAI Chat Completions、Anthropic Messages、OpenAI Responses 和 Models 兼容接口。
- 管理多个上游账号，并按 provider、region、model、pin、会话粘性和冷却状态选号。
- 已存 PAT 的 Qoder 账号（`qoder-pat-v1`）登录、目录、配额、签到和聊天都在 Go 进程内完成，不为该账号启动 Node worker。仍携带旧 `qoder-native-v1` CLI blob 的账号保留每账号一个 Node child process，直到操作者用 PAT 重新登录。其余所有 provider 使用 Go 进程内 adapter，不启动 CLI。
- 稳定接入是 Qoder、WorkBuddy、Trae CN Work，与控制台账号选择器的分组一致；其余已注册 provider 都是实验性的，不承诺生产可用。provider 清单以 `internal/providers/registry.go` 为准，不要把本文或 README 里的枚举当作完整列表。
- 控制台负责账号、密钥、设置、目录、日志、登录、导入和更新操作。
- 这是个人网关，不实现计费、Redis 槽位、多租户商业网关或公开暴露的管理端口。

## 运行时分层

```text
cmd/server
  └── internal/app       进程组装、依赖注入
        ├── internal/server   路由、CORS、OPTIONS、maintenance、webui
        ├── internal/gateway  公有 /v1 协议 HTTP 与 SSE
        ├── internal/console  操作员 /api/* HTTP
        ├── internal/control  控制面编排与目录展示缓存
        ├── internal/runtime  账号生命周期、Qoder worker、刷新与维护循环
        ├── internal/executor 选号、请求准备、分类、冷却与 failover
        ├── internal/adapters Spec+Hooks 装配、RegisterProviders
        ├── internal/core     入站 IR/codec、engine、policy、route、stream、transport、tracectx、reqtiming
        ├── internal/translate 入站解析与公共协议转换
        ├── internal/store    SQLite、迁移、持久化请求记录
        ├── internal/providers provider 注册、协议客户端、adapter 实现
        └── internal/update   托管更新协调器
```

`internal/api` 仅是测试兼容门面，生产启动路径不使用它，也不能在其中新增业务。

## 请求路径

1. `server` 将公有 `/v1/*` 请求交给 `gateway`；控制台请求使用 `/api/v1/*`（旧 `/api/*` 继续兼容一个窗口），再交给 `console`。
2. `gateway` 校验并解析 OpenAI、Anthropic 或 Responses 输入，转换为公共请求模型。
3. `executor` 根据显式账号 pin、会话粘性和账号池选择 runtime，并执行请求准备。
4. provider adapter 或 Qoder worker 负责上游协议、认证、HTTP/SSE 或 Connect-RPC。
5. `executor` 负责错误分类、冷却、重试和 failover；`gateway` 只负责公共协议响应和流式输出。
6. 请求元数据写入日志；不要默认保存 prompt、completion、密钥或凭证内容。

公共协议和 provider 上游协议必须分离。不要在 `gateway` 中拼 provider payload，
也不要让 provider 包接收 `http.ResponseWriter` 或决定 executor 的冷却策略。

## 包职责

| 包 | 负责 | 不负责 |
|---|---|---|
| `accounts` | 账号实体、凭证契约、纯账号规则 | Pool、Manager、HTTP handler |
| `store` | SQLite repository、不可变 migration、持久化 | 路由策略、密钥业务生成 |
| `control` | 账号/密钥/设置/登录/导入/目录 L1/L2 投影 | 公有协议转换、provider payload、上游目录拉取 |
| `runtime` | 账号生命周期、进程表、刷新、维护循环、目录 L0 写入 | 公共协议和选号策略 |
| `executor` | Pool（含每账号目录 L0）、选号、prepare、分类、冷却、failover | SQLite、HTTP handler、具体 provider policy |
| `adapters` | Provider Spec+Hooks、transform 注册、`RegisterProviders` | 具体 provider 登录/配额/协议客户端 |
| `core` | 入站 IR/codec、engine prepare、policy、route、stream、transport、tracectx | SQLite、HTTP handler、provider 业务 |
| `translate` | 入站解析（IR overlay）与公共协议转换 | provider 上游协议、HTTP handler |
| `gateway` | `/v1/*` 校验、转换、SSE 和公共错误 | store、runtime Manager、具体 provider |
| `console` | `/api/*` 解码、授权、错误映射 | store、runtime Manager、具体 provider |
| `server` | 路由和 web UI | 业务策略、store、runtime Manager |
| `app` | 组装依赖和启动关闭 | 领域业务规则 |

## Provider 边界

- Qoder Global 和 Qoder CN 是同一个 `provider=qoder`，通过 `region` 区分，不创建新的 provider family。
- 已存 PAT 的 Qoder 账号不启动 child process。旧 `qoder-native-v1` 账号仍使用独立 HOME 和独立 child process，不共享 WASM context；聊天不加载 CLI bundle。不得为每个请求启动完整 CLI agent。
- Qoder 的 CLI / worker 兼容性版本固定在 `worker/src/compat.mjs`，不兼容时应明确失败。
- Qoder 聊天在 Go 进程内使用 COSY 客户端签名直连网关（[`internal/providers/qoder/cosy.go`](../internal/providers/qoder/cosy.go)）。协议版本只有一个来源：`cosy.go` 的 `COSYVersion` 取自 [`qauth.CosyVersion`](../internal/providers/qoder/qauth/fingerprint.go)，改版本只改那里。支持中国区（`gateway.qoder.com.cn`）和全球区（`api2.qoder.sh`，登录仍走 `api1.qoder.sh`）双端点。
- 所有非 Qoder provider 使用进程内 adapter，不复制 Qoder worker 生命周期，也不得改为每请求启动上游 CLI。
- CodeArts 的 OAuth PKCE 只用于换取短期 STS 凭据，聊天直连 `snap-access.cn-north-4.myhuaweicloud.com` 的 OpenAI 兼容端点。
- provider 负责上游事实映射；executor 负责是否切号、冷却多久和是否 failover。
- Provider 能力、模型目录和 reasoning level 必须以实际 catalog 声明为准，不凭空增加模型能力。
- 模型目录只有一条上游写路径：`runtime` 经 `adapter.Models`（catalog-only 客户端身份 / `versionfeed`）写入 Pool L0；`control.Catalog` 只做 L1（上游）/ L2（网关允许）投影，不再二次拉取或墙钟 TTL 缓存。

## 持久化和安全边界

- SQLite migration 一旦发布，SQL 字节不可修改；新增 schema 必须追加新的编号 migration。
- 供应商级设置（积分/百分比保底、代理、系统提示词处理、可用模型、签到时间）按 `provider + region` 存在 `app_secrets` 的 `provider_settings_v1` 中。服务启动时只为已有账号的 provider region 补一次缺失策略，之后 `store.Get/List` 在读取时把策略叠加成 effective account，供 runtime、目录、签到和账号视图使用；账号行只作为身份与调度的事实源，历史供应商列即使存在也被策略覆盖。保存供应商策略只能刷新 live pool，不得把同一组值批量写回账号行。跨 Provider 聚合模型写入时也必须用同一策略校验成员模型，不能绕过控制台模型列表保存已禁用模型。
- 控制台密钥、客户端密钥和上游凭证是不同的认证边界，不能混用。
- API 返回中不得暴露原始 token、auth blob、密钥明文、host 路径或凭证 payload。
- 管理接口必须认证；默认只绑定本机，不要直接暴露 host 端口到公网。
- 不提交 `.env`、auth blob、token、raw capture、主机 IP、私有部署 runbook。

## 原生协议请求

三个公共入口与上游协议的对应关系、双路径分派，见 [原生协议请求的现状与后续](NATIVE_PROTOCOL_REQUESTS.md)。
该文档状态为 `current`：adapter 声明 `UpstreamDialect` 与可选 `Native*`；同方言优先透传，专有方言（COSY/Solo）重建，跨协议走翻译。`/v1/responses` 在实现 `NativeResponsesStreamer` 时保留原文（Codex/Meta 等）。不要把它读成待实施设计。

生产 Spec 集合由 `adapters.LoadBuiltins` 与 `adapters.RegisterProviders` 共同定义：`TestProtocolCapabilityMatrixFromSpecs` 守卫两者对齐；`openaicompat` 仅为 Spec 壳（无 Runtime 注册）。已下线的供应商不得残留在 LoadBuiltins / RegisterProviders。

## v2 Spec+Hooks 内核

同仓库 trunk-based 生长 `internal/core` 与 `internal/adapters`。入站 IR、路由终选、出站 Spec+Hooks prepare 均为独占路径；`CLI2API_ENGINE`（及 `_PCT` / 单供应商覆盖）为兼容旧部署的 no-op，运行时一律 ModeV2（无 DiffBodies / `[route-shadow]`）。

`app.New` 启动时调用 `adapters.LoadBuiltins`：注册全部嵌入 Spec，并触发 adapter `init`（transform 注册 + 生产 prepare 接缝）。WorkBuddy/Trae（map prepare）、Kimi/Zhipu/FreeMilk/OpenCode（`MaybePrepareJSON`）、Custom raw（`PrepareLive`）一律走 Spec+Hooks。`openaicompat` 的 Spec+Hooks（`PrepareLive`）供 custom OpenAI raw 路径复用；`CLI2API_ENGINE*` 全部是 no-op 兼容环境变量，代码不读取 `CLI2API_ENGINE_CUSTOM` 之类的别名。公共入口是 `engine.ApplyOutboundJSON` / `ApplyOutboundMap` / `MaybePrepareJSON`。`ApplyOutboundMap` 在克隆上执行变换、仅成功后写回；接缝返回 false 时 WorkBuddy/Trae 聊天路径错误关闭，不发送半成品 body。qoder/codex/meta 等 `IdentityTypedBuilder` 保持 identity PrepareBody（由命名 builder 重建 body，不发明 OpenAI transform；adapter 测试守护）。详见 `docs/MIGRATION.md` 生产接缝表。

供应商边界（trichrome）：登录 / 配额 / 上游 chat IO 留在 `internal/providers/*`；Spec+Hooks 与 `adapters.RegisterProviders` 装配在 `internal/adapters`（app/console/control 不直连具体 `providers/*`）。出站变形只允许 Protocol/Compat（`internal/core/policy`），禁止 Operator/invent；invent-shadow（`LogInvent`/`CLI2API_SHADOW_INVENT`）已落在 `core/policy`，`internal/policy` 为兼容再导出。出站 HTTP 经 `internal/core/transport.Factory`（`Default().ClientWithBase`；共享 keep-alive 池含 `MaxIdleConns` / `MaxIdleConnsPerHost` / `MaxConnsPerHost`；Parse/NewTransport/`TransportCache` 同包，`internal/proxy` 为兼容再导出）。`/v1/chat|messages|responses` 入站独占 IR：`translate.ParseChat|ParseMessages|ParseResponses`（`codec.Decode*` + ClientParams overlay；responses 经 `RebuildNativeResponses`，未知顶栏保留 RawMessage）。`codec/legacy` 已删（W22）。Gateway HTTP 壳在 `internal/gateway`；SSE 成帧与 OpenAI delta/usage 解析在 `internal/core/stream`，Relay* 仍由 gateway 编排。路由仍由 `executor.Pool.PickRoute` 权威（过滤）；终选 PreferAccount / least_busy / fill-first / WRR / RR / FEFO（含真实 quota reset 平局打破）/ adaptive / 聚合优先级一律走 `core/route.SelectStateful`；跨 seat 聚合排序/游走走 `core/route.OrderSeats` / `WalkSeats`（executor 只注入 Pool 指标）；聚合文档编译走 `core/route.CompilePipeline` / `CollectPipeline`。SSE 出口沿用同一 egress 客户端并把 `Client.Timeout` 归零（executor 派生），避免截断长生成；流首字节/空闲截止由 `providers.HeadDeadline` / `IdleBody` 与 executor 的 `CLI2API_STREAM_*` 控制。迁移卡见 `docs/migration-cards/`，契约见 `docs/CONTRACT.md`，开关与回滚见 `docs/MIGRATION.md`。安全默认值集中在 `internal/core/policy/security.go`：provider override host、custom LAN/usage、CodeArts image、cloud dial 共用 public/LAN 地址策略；gateway body cap、CORS 和 UI security headers（含 CSP）也从这里读取。轻量 W3C trace 在 `internal/core/tracectx` 建立（入站 `server` 接受或生成 `traceparent`，回写 `X-Trace-Id`；出站经 `core/transport` 的 `traceRoundTripper` 为每次调用注入子 span），不引入 OTel 导出依赖。`server` 提供 `/health`（liveness）与 `/ready`（SQLite 探测 + draining / managed-update Maintenance 状态；Maintenance 时 `/ready` 503 而 `/health` 仍 200），`cmd/server` 收到 SIGTERM 后先 `App.SetDraining()`、短暂 ReadyDrainDelay，再按 `CLI2API_SHUTDOWN_TIMEOUT`（默认 5m）排空；SQLite 经 DSN 启用 WAL + `synchronous=NORMAL`；`CLI2API_MAX_BODY_BYTES` / `CLI2API_MAX_DECOMPRESSED_BODY_BYTES` 由 `config` 注入 `gateway.Handler`，出站 keep-alive 池参数由 `core/transport` 环境变量读取。

**身份适配器契约（identity PrepareBody）**：`TransformIDs()` 为空且 `PrepareBody` 逐字节原样返回的 adapter 必须实现 `Identity() *providerspec.IdentityContract` 并由 `Hooks().Identity` 暴露。`Reason=profile_none` 仅用于 `transform_profile=none`（只叠 ClientParams，如 custom）；`Reason=typed_builder` 用于出站 body 由 typed `translate.ChatRequest` builder 重建、没有 `[]byte` 预处理面的 provider（qoder/codex/meta/devin/deveco/kiro/codearts/command/minimaxcode/qwenwork），并在 `Builder` 注明实际 builder。`internal/conformance.CheckIdentityContract` 由 `TestAllProvidersConformanceFixture` 对全部 18 个 adapter（17 个生产 provider + spec-only openaicompat）双向守卫：已声明的必须对有效/非法 JSON 与空输入都逐字节 identity 且无 trace，未声明的必须至少暴露一个 TransformID，因此删除或新增 transform 而不更新契约会直接测试失败。

## 修改前检查

- 先读 `AGENTS.md`，再按任务需要读 `DESIGN.md`、`CONTRIBUTING.md` 或本摘要。
- 修改路由、冷却、粘性或错误分类时，以当前代码和测试为准，并检查 `executor` 边界。
- 修改 provider 时，不要绕过 adapter/runtime 契约，也不要把协议策略塞进公共 handler。
- 修改控制台 UI 时遵守 `docs/DESIGN.md`，并运行 `cd frontend && npm run sync`。
- 修改行为后运行受影响包测试，再运行 `go test ./...`；检查 `git diff --check`。

详细 provider 协议、真实账号验收、部署主机信息和抓包记录属于本地资料，
不作为本公共摘要的实现来源。

## Admission and ingress budget

- `internal/core/admission` owns the process-wide layers: global, per API key, per provider, and the progressive ingress memory budget. Account slots remain owned by `executor.Pool`.
- Gateway endpoints take global/API-key admission after authentication and before reading the body. Request bodies are charged as they are read/decompressed through `BodyBudget`; wire and inflated byte ceilings still apply.
- Defaults: 128 global, 16 per API key (a key's positive `max_inflight` overrides the default), 32 per provider, 256 MiB ingress budget, and a 90 second `http.Server.ReadTimeout` (`CLI2API_BODY_READ_TIMEOUT`). Streaming responses are not covered by a total request timeout.
- Console identities are exempt from business admission so operator key rotation and recovery stay reachable during saturation.
- Provider slots are acquired at attempt selection in `executor` and released on completion, failover, cancellation, or stream body close.

## Credential keyring and admission evidence

- Production startup (`app.Open`) requires an external operator-supplied AES-256-GCM master key: `CLI2API_MASTER_KEY_FILE`, `CLI2API_MASTER_KEY_ID`, and optional `CLI2API_MASTER_KEY_ROTATION_FILES`. A missing or invalid key fails closed; key bytes are never stored in SQLite or written to logs.
- `internal/core/admission` and `internal/gateway` cover global, per-API-key, per-provider, and progressive ingress budgets; provider/account retry and failover decisions live in `executor` with an exhaustive default budget bounded by the route wall clock. These are code/contract guarantees, not live-host acceptance evidence.
