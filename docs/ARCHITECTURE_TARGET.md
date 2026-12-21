---
id: cli2api-architecture-target
title: Architecture review and target boundaries
scope: [backend, providers, routing, storage, security, frontend]
status: current
read-when: 需要在本轮审计结论之上做结构性改动（协议解析合并、安全策略入口、调度扩展）时
summary: 现状分层核对 + 目标边界与请求生命周期；不替代 ARCHITECTURE_SUMMARY.md，也不复制本地详细契约。
related: [docs/ARCHITECTURE_SUMMARY.md, docs/audit-report.md, docs/refactoring-plan.md, docs/CONTRACT.md]
last-updated: 2026-12-21
---

# 架构核对与目标边界

> 命名说明：审计任务把这份文档命名为 `docs/architecture.md`。该路径在
> `.gitignore` 中与本地专属的 `docs/ARCHITECTURE.md`（大小写不敏感平台同一个
> 文件）冲突，因此在仓库内改用本文件名。快速上手仍以
> [`docs/ARCHITECTURE_SUMMARY.md`](ARCHITECTURE_SUMMARY.md) 为唯一公共入口；
> 本文只补充“现状核对 + 目标边界”，不重复包清单。

## 1. 现状核对（以当前代码为准）

### 1.1 分层与依赖方向

```text
cmd/server
  └── internal/app ──► server ──► gateway ──► executor ──► core/{route,engine,stream,transport}
                        │            │            │
                        │            │            └──► providers/*（进程内 adapter / Qoder COSY）
                        │            └──► translate（入站解析）+ control（目录投影）
                        └──► console ──► control ──► store
                                       runtime ──► store + executor.Pool
```

核对结论：

- 依赖方向与 `docs/ARCHITECTURE_SUMMARY.md` 一致，未发现反向依赖；`accounts` 不 import `runtime` / `executor`；`gateway` / `console` / `server` 不 import `store` / `runtime.Manager`。
- `executor.Prepare` 不接收 `*http.Request`，也不 import `store`；gateway/console 不 import `internal/api`（该包仍是 test-only 门面）。
- 唯一存在的嵌套锁序是 `runtime.Manager.mu → executor.Pool.mu`（`manager_recovery.go`），反方向不存在；`Pool` 的 observer 在释放锁之后回调，这条隐式契约**没有文档化**（见 §4.3）。
- 数据面（`gateway` → `executor` → provider）与管理面（`console` → `control` → `store`）在代码上分开，但**共享同一个 SQLite 连接**（`SetMaxOpenConns(1)`），因此“逻辑分离、物理共享”是现状事实。

### 1.2 请求生命周期（以 `/v1/chat/completions` 流式为例）

| 阶段 | 位置 | 现状要点 |
|---|---|---|
| 路由与 CORS | `server.Handler` | 四条 `/v1` 路径有 CORS；`OPTIONS` 直接 204；维护窗口返回 503 |
| 解码 | `gateway.readConversationBody` | 64 MiB 上限 + 解压后上限；先读 `limit+1` 再判 413 |
| 会话标识 | `gateway.conversationIDFromRequest` | 本轮改为按需整包解码 |
| 入站解析 | `translate.ParseChat`（经 `core/codec`） | IR overlay，未知顶层键保留为 `RawMessage` |
| 准备 | `executor.Prepare` | 生成 request id、写 `request_logs` 起点、解析 model/provider/region、算 session key、shard 回退 |
| 选号 | `executor.Pool.PickRoute` → `core/route.SelectStateful` | 单次 O(accounts) 扫描 + 排序；策略在 `core/route` |
| 招租 | `executor.acquireInFlight` | `MaxInFlight` 在此强制；`PickRoute` 里的 `itemSaturated` 只是预判 |
| 上游 | provider adapter | 复用 `core/transport.SharedRoundTripper`；流式把 `Client.Timeout` 归零 |
| 首字节 | `executor.probeStreamBody` | 只在首个 `data:` 帧之前允许 failover |
| 流式转发 | `gateway.relayOpenAIStreamWithUsageSource` | 逐行/逐帧写 + flush；本轮去掉每分片两次 JSON 解析 |
| 收尾 | `gateway.finishCompatibility` + `logs.RequestRecorder` | 异步有界队列写 `request_logs`；队列满丢弃 |

### 1.3 协议适配现状

- 三个公共入口各自独占一条入站路径：`ParseChat` / `ParseMessages` / `ParseResponses`（`translate` + `core/codec`）。
- 出站靠 adapter 声明的 `UpstreamDialect` 与可选 `Native*` 接口分派：同方言透传、专有方言重建、跨协议翻译（`docs/NATIVE_PROTOCOL_REQUESTS.md` 为现状而非待办）。
- 已确认的语义偏差（本轮未修，见审计 §3.2/§3.3）：同一 body 在一次请求内被解析 4–6 次；转换流把整段回复缓存进 `strings.Builder` 而消费方并不读取。

### 1.4 账号、调度与故障恢复

- 账号状态由 `accounts` 定义 + `executor.Pool` 持有；冷却拆成 gateway/upstream 两个时钟，账号级与模型级分开（`ModelDownUntil` 等 5 张 map）。
- 调度策略：RR / WRR / least_busy / fill-first / FEFO / adaptive / 聚合优先级，统一走 `core/route.SelectStateful`；跨 seat 聚合走 `OrderSeats` / `WalkSeats`。
- 会话粘性默认开启（`ContentSessionSeed` 兜底），`Pool` 端有容量上限 10,000 + 1h TTL 的 LRU。
- 重试边界明确：每类错误有独立预算（`RetryPolicy`），总尝试上限 256，总墙钟预算 2–5 分钟，首字节后禁止 failover。
- 本轮修复：账号级 quota 冷却不再只有 Devin 会触发重新探测（`docs/audit-report.md` §2.10）。

### 1.5 数据与配置

- `store` 单文件 SQLite，DSN 固定 `WAL + synchronous=NORMAL + busy_timeout=5000 + cache_size(-8192)`；迁移按编号追加，已发布 SQL 字节不可改。
- 保留期：明细 7 天 / 20,000 行，汇总 730 天；本轮把清理从丢弃队列移出。
- 配置只来自环境变量（`internal/config`），密钥类配置落后落到 `app_secrets` 表且数据库优先于环境。

### 1.6 安全边界

- 三条互不复用的认证边界：控制台密钥（常量时间比较）、客户端密钥（SHA-256 查表）、上游凭证（AES-256-GCM，主密钥同在 `app_secrets`）。
- 默认 `HOST=127.0.0.1`；容器内 `0.0.0.0`，靠端口映射约束（当前生产映射到 `0.0.0.0`，见审计 §3.9）。
- 本轮补上日志脱敏覆盖 stderr；`/v1` 未知路径不再返回纯文本 404。

## 2. 目标边界（建议，按性价比排序）

### 2.1 协议层：一次解析、多次消费

目标：`translate.Parse*` 成为**唯一**把 body 变成 IR 的地方；它返回的 IR 附带会话标识、tool 名称映射、rectify 结论，后续任何层不再重新解码 body。

- 现状违反点：`conversationIDFromRequest`（本轮已按需化）、`shouldRectifyAnthropicRequest`、`ParseResponses` 与 `codec.DecodeResponses` 与 `native.Compat()` 三次解码、`ResponseToolNames` 再复制。
- 收益：`/v1/responses` 至少省掉 3 次整包解码；`/v1/messages` 省掉 2 次。
- 风险：`translate` 与 `core/codec` 的职责边界要重画；`NativeRequest` 必须保持逐字节原样（provider 依赖它做 identity prepare）。
- 验收：`docs/NATIVE_PROTOCOL_REQUESTS.md` 的能力矩阵测试全绿；新增针对 `/v1/responses` 的解码次数/分配基准。

### 2.2 安全策略：单一入口

目标：把分散的 SSRF / CORS / CSP / 请求体上限 / 代理策略收敛为 `internal/policy`（或 `config`）中的一份显式策略，`server`、`providers/custom`、`console` 只读取它。

- 现状：`providers/custom/credential.go`、`providers/custom/usage_fetch_guard.go`、`server/middleware.go`、`gateway/request_body.go` 各自实现。
- 收益：可整体检视；新增 provider 不会漏掉防护。
- 风险：`custom` 的 SSRF 规则已经有测试，抽取时不能弱化（元数据域名、link-local 必须继续拒绝）。
- 验收：现有 custom 相关测试不变通过 + 一份策略表测试。

### 2.3 管理面：版本化前缀

目标：`/api/*` 引入显式版本（如 `/api/v1/*` 或 `X-CLI2API-API-Version`），为破坏性变更留窗口。

- 现状：无版本前缀（CLIProxyAPI 已给出 `/v0` → `/v8` 的退役范例）。
- 风险：前端同步改动较大；收益主要是长期可维护性，因此排在 2.1/2.2 之后。

### 2.4 调度：配额窗口预测

目标：在 FEFO 之上补“窗口何时重置”的维度（`QuotaInfo.Windows` 已带 `ResetAt` 一类字段时优先用真实数据，缺失则不发明）。

- 约束：`AGENTS.md` 明确禁止发明模型能力/推理档位；同理，没有上游重置时间就不能推测。
- 验收：只有当 provider 真实上报重置时间时才参与排序。

### 2.5 可观测：把“网关自身开销”与“上游耗时”分开

目标：`request_logs` 已有 `ttfb_ms` / `latency_ms`；再补“网关入站解析 → 上游开始发送”的分段，用于证明网关自身不是瓶颈。

- 现状：`executor` 有 `started`，gateway 有首字节时间，但没有“解析完成时刻”。
- 收益：性能回归可定位到段。
- 风险：新增列需要新 migration（不可改已发布 SQL）。

## 3. 明确不做的事

- 引入 Redis / PostgreSQL / ClickHouse / 消息队列：生产实测 80 MiB RSS、7.7% CPU、26 天 49k 请求，SQLite 单连接不是瓶颈。
- 多租户、计费、支付、虚拟密钥、预算治理：与 `AGENTS.md` 的“个人专用网关”定位冲突。
- 拆分成独立服务：模块化单体的边界已经清晰，拆分只增加运维面。
- 为每个 provider 启动 CLI 进程：与 `AGENTS.md` 的硬性约束冲突。

## 4. 已知结构性问题（记录，不在本轮改动）

### 4.1 `Pool` 与 `Manager` 的锁耦合

`Manager.mu` 在 `manager_process.go:114` 处跨越 `store.Get` 调用持有；这是管理员路径，不影响数据面，但一旦 `store` 变慢就会阻塞 `watchAccount` 退出与 liveness 探测。

### 4.2 `Pool` 热路径的多次入锁

单次非流式成功请求要进 `p.mu` 6–8 次（`ByID` / `PickRoute` / `RetryAfter` / `Acquire` / `Release` / `MarkOK` / `ObserveAdaptiveLatency`），每次都是 O(accounts) 扫描。账号数量少时无感，但这是“账号数一多就退化”的形状。

### 4.3 未文档化的隐式契约

`Pool.ForEach` 的回调里不得回调 `Manager`（observer 在解锁后触发）。这条契约是 `executor` 与 `runtime` 之间唯一的隐式耦合点，应写进包文档。

### 4.4 三份 `writeErr` 契约

`gateway/http.go`（带分类头）、`console/http.go`、`server/http.go`、`update/coordinator.go`、`updater/service.go` 各有一份 JSON 错误写出，头策略不同。收敛时要注意 `X-CLI2API-Error-Source` 的语义（gateway 发起 vs 上游返回）。

## 5. 迁移与回滚

- 本轮改动全部是行为修复与优化，无 schema 变更、无配置格式变更、无 API 破坏性变更（唯一语义收紧：`/v1/models` 拒绝非 GET；未知 `/v1` 路径从纯文本 404 变 JSON 404）。
- 回滚方式：镜像回退到上一 tag；数据库无需回滚（没有任何 migration 变化）。
- 部署前必须备份 `data/qoder.db`（`VACUUM INTO` 或冷拷贝），见 `docs/PRIVATE_DEPLOYMENT.md` 的本地流程。
