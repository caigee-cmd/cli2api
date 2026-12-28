---
id: cli2api-architecture-target
title: Architecture review and target boundaries
scope: [backend, providers, routing, storage, security, frontend]
status: current
read-when: 需要在本轮审计结论之上做结构性改动（协议解析合并、安全策略入口、调度扩展）时
summary: 现状分层核对 + 目标边界与请求生命周期；不替代 ARCHITECTURE_SUMMARY.md，也不复制本地详细契约。
related: [docs/ARCHITECTURE_SUMMARY.md, docs/audit-report.md, docs/refactoring-plan.md, docs/CONTRACT.md]
last-updated: 2026-12-23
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
- 数据面（`gateway` → `executor` → provider）与管理面（`console` → `control` → `store`）在代码上分开，共享同一个 SQLite 文件；store 使用一个写连接和四个 `query_only=1` 只读连接（R19）。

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
- 早期审计确认的重复解析与转换流完整回复缓存已分别按 R11、R16 修复。后续协议合并仍须保留原生 body 逐字节透传契约，并用当前实现和基准确认剩余解析成本。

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
- 默认 `HOST=127.0.0.1`；容器内 `0.0.0.0`。2026-12-21 生产部署快照将宿主端口映射到 `0.0.0.0`，认证失败限流见审计 §3.2。
- 本轮补上日志脱敏覆盖 stderr；`/v1` 未知路径不再返回纯文本 404。

## 2. 目标边界（建议，按性价比排序）

### 2.1 协议层：一次解析、多次消费

目标：继续收敛解析边界。R11 已复用 Responses 顶层成员、Messages wire/session 解析和工具元数据解析，原生 body 继续逐字节保留。剩余工作以当前 profile 和可重复基准确认。

- 当前约束：provider identity prepare 依赖原始 body；任何新增 IR 共享都必须保留该行为。已完成的解析复用细节见 `docs/refactoring-plan.md` R11。
- 收益：`/v1/responses` 至少省掉 3 次整包解码；`/v1/messages` 省掉 2 次。
- 风险：`translate` 与 `core/codec` 的职责边界要重画；`NativeRequest` 必须保持逐字节原样（provider 依赖它做 identity prepare）。
- 验收：`docs/NATIVE_PROTOCOL_REQUESTS.md` 的能力矩阵测试全绿；新增针对 `/v1/responses` 的解码次数/分配基准。

### 2.2 安全策略：单一入口

目标：维护已建立的共享安全策略，并审查新增 provider 是否继续使用同一入口。SSRF、请求体上限、CORS 和 UI 安全头策略已在 R12 汇总到 `internal/core/policy`。

- 现状：provider、server 和 gateway 入口读取共享策略；provider-specific host authorization 仍保留明确调用点。
- 收益：可整体检视；新增 provider 不会漏掉防护。
- 风险：`custom` 的 SSRF 规则已经有测试，抽取时不能弱化（元数据域名、link-local 必须继续拒绝）。
- 验收：现有 custom 相关测试不变通过 + 一份策略表测试。

### 2.3 管理面：版本化前缀

目标：维护已完成的 `/api/v1/*` 与 `X-CLI2API-API-Version: 1` 契约。旧 `/api/*` 目前仍在兼容窗口内。

- 现状：`server` 将版本前缀映射到既有 console handler；前端统一发送版本头，详见 R13。
- 风险：前端同步改动较大；收益主要是长期可维护性，因此排在 2.1/2.2 之后。

### 2.4 调度：配额窗口预测

目标：维护已实现的 reset-time tie-break。R14 只在同一 provider family 的已知剩余额度相等、且所有候选都报告未来 reset time 时启用。

- 约束：`AGENTS.md` 明确禁止发明模型能力/推理档位；同理，没有上游重置时间就不能推测。
- 验收：保留 `TestSelectFEFOEqualRemainingUsesSoonestReset`、`TestSelectFEFOMissingResetPreservesRoundRobin` 和相关候选测试。

### 2.5 可观测：把“网关自身开销”与“上游耗时”分开

目标：维护现有网关分段指标，并继续分别观察解析和首个 provider attempt 开始时间。

- 现状：migration 044 已加入 `parse_ms` / `upstream_start_ms`，统计接口提供 avg/p50/p95。
- 收益：性能回归可定位到段。
- 迁移：parse/upstream-start 字段已在 migration 044 追加；后续字段仍须新建编号 migration。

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

### 4.4 五份 `writeErr` 契约

`gateway/http.go`（带分类头）、`console/http.go`、`server/http.go`、`update/coordinator.go`、`updater/service.go` 各有一份 JSON 错误写出，头策略不同。收敛时要注意 `X-CLI2API-Error-Source` 的语义（gateway 发起 vs 上游返回）。

## 5. 迁移与回滚

- R11–R20 包括 migration 044 与 045。schema 采用追加迁移，镜像回退不回退数据库 schema；部署前创建并验证 SQLite 备份。
- 生产 v0.8.20 在 2026-12-23 的 `/health` 与 `/ready` 报告 commit `84be412b245834de9df1adf2af1e3ac9b1612354`。故障回滚尚未在真实环境执行，线上 rollback acceptance 仍待验收。
- 部署和备份入口见 `deploy/README.md` 与 `docs/DEVELOPMENT.md`。
