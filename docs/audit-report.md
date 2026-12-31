---
id: cli2api-audit-report
title: Project audit report
scope: [backend, frontend, storage, security, build]
status: canonical
read-when: 需要了解本轮审计范围、证据来源、已修复与未修复缺陷时
summary: 基于生产快照、基准测试和代码走查的项目审计结论；缺陷按证据分级，修复项标注提交。
related: [docs/ARCHITECTURE_TARGET.md, docs/ARCHITECTURE_SUMMARY.md, docs/refactoring-plan.md, docs/competitor-research.md, docs/PERF.md]
last-updated: 2026-12-31
---

# CLI2API 审计报告

## 1. 审计范围与方法

| 维度 | 方法 | 证据 |
|---|---|---|
| 代码 | 逐包走查 `gateway` / `core` / `translate` / `executor` / `runtime` / `store` / `logs` / `console` / `server` / `app` | 仓库当前工作树 |
| 生产行为 | 只读快照 + 容器指标 + 日志聚类 | 生产主机 SQLite 快照（2026-12-21T10:02，48,961 条请求记录）、容器指标和日志 |
| 性能 | 仓库既有 benchmark + 新增 benchmark，`-benchmem` | `go test -bench ... -benchmem`，见 §4 |
| 正确性 | 全量 `go test ./...`、`go vet ./...`、`go test -race`（CI） | 本地与 CI 结果 |
| 协议 | 对照实现与测试阅读 `NATIVE_PROTOCOL_REQUESTS.md` 与 `gateway/*_test.go` | 仓库文档 + 测试 |

生产快照的可用事实（本次判断的依据）：

- 请求总量 48,961，时间跨度 2026-11-25 → 2026-12-21。
- provider 分布：workbuddy 31,716 / codearts 9,853 / trae 5,161 / custom 2,186 / 空 45。
- 状态分布：ok 47,344；incomplete 1,440；error 142；canceled 34。
- 延迟（ok 样本，n=47,344）：`latency_ms` p50 5,038 / p95 23,255 / p99 45,572；`ttfb_ms` p50 2,502 / p95 10,172 / p99 20,512。
- 缓存命中：47,344 条 ok 请求中 42,707 条 `cache_read_tokens > 0`，平均 `prompt_tokens` 293,220，平均 `cache_read_tokens` 265,684。
- 重试：`attempt_count=1` 48,233；2 次 589；3 次 78；≥4 次 17。
- 容器资源：稳态 80 MiB RSS、CPU 7.7%（2 vCPU / 1.6 GiB 主机）。

结论先行：这是一个**已经高度优化过**的个人网关。本轮的价值不在“推倒重来”，而在于消除语义缺陷、削掉每请求的重复解析、并修好会长期积累的运维性问题。

## 2. 已确认并修复的缺陷

### 2.1 流结束原因被 usage 帧清空（正确性，已修复）

`internal/core/stream/openai.go` 的 `ParseUsagePayloadWithSource` 从不填充 `RelayStats.FinishReason`，而 `internal/gateway/openai_stream.go` 在合并 usage 后无条件执行 `stats.FinishReason = usage.FinishReason`。当上游把 `finish_reason` 与 `usage` 放在同一个分片（OpenAI 兼容实现常见）且没有尾部 `[DONE]` 时：

1. 第一遍扫描记录 `finish_reason="stop"`；
2. usage 合并把它清成 `""`；
3. `!sawDone` 的救援分支因为 `stats.FinishReason == ""` 无法触发；
4. 客户端收到 `upstream_stream_incomplete`（HTTP 502）。

修复：仅在 `usage.FinishReason != ""` 时覆盖（`MergeUsage` 本来就有同样的保护）。回归测试 `TestRelayOpenAIStreamKeepsFinishReasonWhenUsageSharesTheChunk`。

### 2.2 流式转发每分片解析两次（性能，已修复）

同一文件的两步循环对每个 `data:` 行各做一次完整 `json.Unmarshal`：`SSEDeltaFinishReason` 与 `parseStreamUsageLineWithSource`。内容分片既不携带 `finish_reason` 也不携带 `usage`，两次解析全部是浪费。

修复：先用 `stream.StringMayCarryFinishReason` / `StringMayCarryUsage` 做零分配字节扫描；命中才解析。无法出现漏判：两者都是带引号的 JSON 成员名。

同一路径上还有两处每帧开销：`lines := make([]string, 0, len(frame))` 每帧新建切片，以及 `strings.Join(lines,"\n")+"\n\n"` 每帧拼接一个出站字符串。改为帧切片原地压缩、整条流复用一个 `out []byte`。

实测：`BenchmarkRelayOpenAIStream`（201 事件）0.77 ms / 4484 次分配 → 0.26 ms / 1059 次（字节门控）→ **0.20 ms / 453 次**（原地压缩 + 复用缓冲）。

### 2.3 会话标识强制整包解码（性能，已修复）

`conversationIDFromRequest` 对每个请求把整个 body 解码成 `map[string]json.RawMessage`（Agent 请求体常达数百 KB，平均 prompt 29 万 token）。由请求头驱动的客户端（Codex 的 `Session-Id` / `Thread-Id`）根本不需要这次解码。

修复：按需解码。body 里没有 `"metadata"` 且没有会话别名时不解析；命中会话头就直接返回。

实测：128 KB body + 会话头 311 µs / 58 KB / 29 allocs → 12 µs / 32 B / 2 allocs。

### 2.4 工具名每次请求都重新编码（性能，已修复）

`translate.SanitizeChatToolNames` 无论是否需要改写，都把 `tools` 数组逐项解码并重新 `json.Marshal`。绝大多数客户端声明的名称本来就合规。

修复：`rewriteToolObjectTracked` 返回是否真的改变；数组只在有改动时才重新编码。

### 2.5 Anthropic thinking 清理器无条件整包走查（性能，已修复）

`RectifyAnthropicRequest` 默认开启，对每条消息、每个 content block 逐个 `json.Unmarshal`，即使 body 里根本没有 thinking 块或签名字段。

修复：入口按字节门控（`thinking"` / `"signature"`）。语义变化：无效 JSON 现在由后续的 `ParseMessages` 报错（仍是 400），而不是由清理器报错。

### 2.6 每请求两条 reasoning 日志（噪声 + 成本，已修复）

`executor.Prepare` 与 `executor.logResolvedReasoning` 各写一条 stderr 日志，每条请求两次。生产日志中这是绝对主体（`request reasoning` / `chat reasoning resolved` 各占一半）。

两个值本来就持久化在 `request_logs.requested_reasoning` / `resolved_reasoning` 并显示在控制台。修复：改由 `CLI2API_REASONING_DEBUG` 显式开启。

### 2.7 `/v1/models` 接受任意方法（HTTP 语义，已修复）

`HandleModels` 没有方法检查，`DELETE /v1/models` 返回 200 模型列表。

修复：仅 GET/HEAD，其余 405 + `Allow`。同时给三个 POST 入口的 405 补上 `Allow`，并让未知 `/v1/...` 路径返回 JSON 错误结构（此前落到 SPA 的纯文本 `404 page not found`，SDK 无法解析）。

### 2.8 保留期清理与请求日志共用丢队列（运维，已修复）

`logs.RequestRecorder.purgeOnce` 把清理任务投进 `queue`（容量 256，满即丢弃）。网关繁忙时清理可能被静默丢弃，`request_logs` 会无界增长。

修复：清理跑在自己的 goroutine 上（`PurgeLoop` 本来就独占一个），不再经过丢弃队列。

### 2.9 stderr 日志未脱敏（安全，已修复）

`logs.Ring` 写入前脱敏，但 `app.New` 用 `io.MultiWriter(os.Stderr, ring)` 直连标准错误，容器日志里的凭据明文保留。

修复：`logs.RedactingWriter` 在 fan-out 之前统一脱敏，`log` 与子进程输出两条链路都覆盖。

### 2.10 配额冷却后快照永久过期（可靠性，已修复）

`runtime.quotaNeedsRevalidation` 只对 Devin 的账号级配额冷却做重新探测。其它 provider 被 429 判为 `quota` 后，账号级冷却最长 24 小时，期间缓存的配额快照不再刷新：控制台看到的是过期数据，也没有任何自动恢复路径。

修复：对所有 provider 的账号级 quota 冷却都触发一次探测（探测受既有 per-account 探测阶梯限流，只读），并在探测结果**证明仍有容量**时解除账号级冷却。

解除的判据是证据而非猜测（`runtime.quotaInfoShowsCapacity`）：有 windows/packages 时要求**每个**桶都还有余量，只有数字时要求 `Remaining > 0`；仅凭 `Percentage` 不解锁（它的方向不在契约里），provider 完全不报配额时也永不解锁。这样既不会让「不报配额」的 provider 靠沉默清掉冷却，也不会在某个窗口已耗尽时把账号放回去。

这套逻辑原来只对 Devin 生效（`clearRecoveredDevinQuota`），现在改名为 `clearRecoveredQuotaCooldown` 覆盖全部 provider；Devin 原有的「所有窗口都必须有余量」要求由同一判据保留。

### 2.11 全新安装拿不到控制台密钥（可用性 / 严重，已修复）

启动时 `app.New` 只打印生成密钥的 8 位前缀（`[security] initialized API key ... %s***`），而 `PROXY_API_KEY` 被 `internal/config` 明确忽略（`TestLoadDoesNotReadAPIKeyFromEnvironment` 守卫生效），控制台自身的密钥轮换接口也需要先认证。三者叠加的结果是：**全新部署无法登录**，只能去 SQLite 里手工取 `app_secrets`。

这不是本轮引入的，而是 `d948b0cd`（“boot log prints a key prefix only”）带来的安全收敛漏掉了恢复路径。

修复：`app.publishConsoleKey` 把当前密钥写入 `<dataDir>/admin-key.txt`（0600），轮换后下次启动刷新，日志只打印路径。该文件与 SQLite 同目录，SQLite 里本来就存着同一个值，因此没有扩大信任边界。`deploy/README.md` 改为从该文件读取。

### 2.12 `/v1/responses` 为读工具名复制并重新解析整包（性能，已修复）

`gateway/responses.go` 在 `translated.ToolNames` 为空时调用 `translate.ResponseToolNames(execution.NativeRequest.Body())`：`Body()` 先复制整个请求体，`ResponseToolNames` 再把这份副本解析一遍。

修复：新增 `NativeResponsesRequest.ToolNames()`，直接复用校验阶段已解出的 `tools` 成员。

实测（120 轮 Codex 形态请求体）：215 µs / 48 KB → **13.9 µs / 6.8 KB**。

### 2.13 转换流保留整段回复（性能/内存，已修复）

`gateway/compat_stream.go` 的 `streamedChatOutput` 无条件把全部 content/reasoning 写进 `strings.Builder`。Responses 转换器确实需要全文（要生成 `response.output_text.done`），但 Anthropic 转换器逐条下发增量、从不读这两段文本，等于为一个 200 KB 的回复多留了一份完整副本。

修复：`consumeOpenAIStream` 增加 `collectText` 参数，Anthropic 路径传 false；首 Token 判定改用始终累加的 `textBytes`，因此判定语义不变。

实测（400×512 B，约 205 KB 文本）：4.37–4.51 ms / 3.59 MB → **3.58–3.93 ms / 2.68 MB**（少约 0.9 MB，快约 17%）。

### 2.14 概览页直接显示 RFC3339 原文（界面，已修复）

概览页头部把服务端的 `overview.time` 原样渲染成 `2026-12-21T11:01:15+08:00`。改为按本机时钟格式化，与「资源占用」卡片里 `sampled_at` 的处理方式一致。

### 2.15 Responses/Messages 顶层请求被重复解码（性能，已修复）

`/v1/responses` 在校验、IR overlay 和 `Compat()` 中重复解码同一个顶层对象；`/v1/messages` 也先 unmarshal 到 wire struct，再通过 codec 解码一份字段完全相同的数据。此外，共享请求读取器在协议解析前还会把整个 body 解码成 `json.RawMessage` 后立即丢弃，长历史请求因此多付一次整包复制。

修复：Responses 的 IR overlay 与兼容转换直接复用 `ParseNativeResponses` 已持有的顶层成员，并通过结构化扫描校验 input item，避免为每个 turn 分配 `RawMessage`；Messages 删除重复的 IR overlay；共享读取器只负责限额读取，JSON 校验和错误文本由协议入口负责，畸形 body 的旧错误文本通过冷路径保留。畸形输入才执行第二次 decoder，正常请求不再复制整包。

实测：20 turn Responses 解析 190 µs / 133 allocs → **59 µs / 55 allocs**；Messages 解析约 52–77 µs / 99 allocs → **26 µs / 61 allocs**；300 KB 请求体读取约 290 µs → **18 µs**。

### 2.16 SQLite 聚合查询阻塞请求日志写入（可靠性，已修复）

共享单连接下，`SummarizeModelCosts` / usage 聚合等控制台查询会占住唯一连接；审计快照上 49k 行成本查询已需 92 ms，按 730 天窗口增长到约 70 万行时，足以让容量 256 的异步请求日志队列丢行。SQLite 本身已启用 WAL，读写并不需要互斥。

修复：保留单写池（维持既有事务串行语义），新增 4 个 `query_only=1` 的读连接；请求日志列表、stats/usage/cost 汇总和请求详情统一走读池。读连接仍带 `busy_timeout` 与 page cache，`Close`/`ReplaceDB` 会同时收拢两个池。

验证：`TestStoreSeparatesWriterAndQueryOnlyReaders` 验证 1 写 / 4 只读连接且读池拒绝 schema 写入；`TestReadPoolServesRequestLogViewsDuringWriterTransaction` 在写事务持锁期间并发完成日志列表、stats 与成本聚合；`go test -race ./internal/store` 通过。

### 2.17 Messages 会话与 rectifier 重复消费请求（性能，已修复）

Anthropic Messages 入口为判断 rectifier 单独解码 `model`，随后又整包解码 wire request；没有会话头的客户端还会为 body alias 再解码一份顶层 map。

修复：`translate.ParseMessagesEnvelope` 一次同时返回 wire 请求和会话 hints；gateway 直接使用已解析 model 判断 rectifier，只有 rectifier 实际改写 body 时才重新解析；`conversationIDFromMessages` 使用 hints 恢复与旧逻辑完全一致的头/body 优先级，不再解码整包 map。Messages 解析约 52–77 µs / 99 allocs → 26 µs / 63 allocs；额外 2 次分配来自会话 hints，但消除了独立 model decode 和 body alias map。

验证：`TestParseMessagesEnvelopeCarriesWireAndSession` 与 `TestConversationIDFromMessagesMatchesLegacyParser` 覆盖 wire 字段、会话别名、metadata 和 header 优先级。

### 2.18 网关自身耗时不可分段（可观测性，已修复）

`request_logs` 只有 `ttfb_ms` / `latency_ms`，无法把入站体解析、路由准备和首个上游尝试分开；出现慢请求时只能看到总延迟，不能证明时间花在网关还是上游。

修复：新增 migration `044_request_log_gateway_timing.sql` 的两个可空列 `parse_ms` / `upstream_start_ms`。gateway 在请求入口建立 request-local 计时样本，解析完成后标记一次；executor 在创建异步 request log 时写入解析耗时；recorder 只在首个 provider attempt 上计算 `started_at - request_open.started_at`，后续 failover 不会移动这个边界。统计接口新增 `gateway.parse_*` / `gateway.upstream_start_*` 的 avg、p50、p95，概览和日志详情直接显示；日志写入仍走原有异步队列。

验证：`TestChatRequestLogsGatewayTiming` 覆盖真实网关到 recorder 的端到端链路；`TestRecorderPublishesFirstUpstreamStart` 覆盖首个 attempt 边界与 failover 不变性；`TestRequestLogGatewayTimingRoundTripAndStats` 覆盖 migration、读写与统计；`TestSampleTracksFirstMilestones` / `TestSampleRejectsBackwardsMilestones` 覆盖计时样本边界。

### 2.19 SSRF 与 HTTP 安全默认值重复实现（安全结构，已修复）

provider override host 的地址分类、custom LAN/usage guard、CodeArts image fetch 和 cloud dial guard 各自维护一份 private/link-local/CGNAT/public 判断；body 上限、CORS 和 UI 安全头也散落在不同层。任何一份漂移都会让新增 provider 或新入口获得不同保护。

修复：新增 `internal/core/policy/security.go` 作为共享策略入口，集中 `IsPublicIP` / `IsLANBlockedIP` / `ValidatePublicHost` / `ValidateLANHost`、gateway body cap、CORS 默认值和 UI security headers（含 `Content-Security-Policy`）。8 个 provider 的 override host、custom、CodeArts 和 cloud dial guard 改为读取同一地址表；custom LAN 仍允许 loopback/RFC1918，cloud/usage 仍只允许 public（loopback 例外按原契约保留）。

验证：`internal/core/policy` 新增 public-IP 和 host-policy 表测试；全部 provider、custom、CodeArts、server 既有测试通过；全量 `go test ./...`、`go vet ./...` 和格式检查通过。

### 2.20 控制台 API 没有版本边界（结构，已修复）

`/api/*` 的路径、参数和响应形状直接暴露给控制台前端；任何破坏性改动都要求前后端同一时刻上线，回滚窗口不存在。

修复：server 接受 `/api/v1/*` 并将其内部重写到既有 `/api/*` 路由，同时保留旧 `/api/*` 兼容窗口；所有 console 响应返回 `X-CLI2API-API-Version: 1`。前端 `apiFetch` 统一发送版本头，`versionedApiPath` 统一给旧调用加 v1 前缀，事件流和 `/api/chat` 流式请求走同一入口。未知版本返回 400 `unsupported_api_version`。

验证：`TestResolveConsoleAPIRequest` 覆盖重写、查询保留、旧前缀和未知版本；`TestVersionedConsoleRouteAndResponseHeader` 覆盖真实 mux 和响应头；前端 `apiVersion.test.ts` 覆盖路径转换，build/lint/test 通过。

### 2.21 账号页后台 quota 502 噪声与设置 placeholder 截断（界面/可用性，已修复）

生产视觉验收发现账号页挂载时会对从未上报 quota 的账号发起强制 quota 刷新；上游返回空响应时接口按 502 返回，浏览器即使捕获 Promise 仍会在控制台记录失败资源。系统设置的全局代理 placeholder 也因复用较长文案被窄输入框截断。

修复：账号页初始缺失 quota 刷新改为非强制后台刷新，手动“更新状态”仍保留强制语义；系统设置使用独立的短占位文案。相关页面在真实生产数据下重新验收。

### 2.22 FEFO 缺少配额窗口重置维度（调度，已修复）

FEFO 只按 credit package 的最近到期日分组，provider 已经上报的 `QuotaWindow.ResetAt` 没有参与平局决策；当剩余量相同时，只能继续 round-robin。

修复：在 core route 和 executor legacy parity projection 中携带 `remaining/reset_at`；只有同一 provider family 内所有候选都存在已知且相等的剩余量、并且都有未来 reset 时间时，才按最早 reset 打破 FEFO 平局。缺字段、解析失败或剩余量不同都保留原行为。当前生产没有 reset_at 信号，因此实时调度未改变；Devin adapter 已提供该字段，后续账号接入会自动生效。

验证：core route 的 equal/missing/different remaining 三组测试与 executor projection/reset 测试；全量 `go test ./...`、`go vet ./...`、`go test -race ./internal/core/route ./internal/executor` 通过。

### 2.23 request_logs 明细上限会丢失汇总历史（可靠性，已修复）

`store.PurgeRequestLogs` 的 20,000 行明细上限原先通过整行删除实现；流量超过上限时，最老明细行的 usage、token、cost 汇总列也会一起消失，使长期统计被提前截断。

修复：上限只裁剪昂贵的明细。最老的超额行现在删除 attempt / usage / stream 子记录并清空详情文本，但保留 `request_logs` 的汇总列和 `detail_expired=1` 标记；超过总保留期的行仍按时间删除。明细查询上限、长期汇总窗口和数据库体积边界因此各自独立生效。

验证：`TestRequestLogsCapExpiresOldestDetailAndKeepsTotals` 覆盖只过期最老两行、保留全部五行、删除三张子表的明细且保持新鲜行完整；`TestPurgeRequestLogsCapIgnoresTotalsOnlyRows` 与全量 store/logs 测试通过。

### 2.24 聚合密钥的模型列表依赖供应商目录与 HTTP 缓存（正确性，已修复）

开启“跨供应商模型聚合”的密钥本应以已启用调度组为唯一列表来源，但实现先合并实时供应商目录：目录为空、尚未刷新或暂时缺少某个成员时，配置中的逻辑模型会少返回；同时 `/v1/models` 未发送 `Cache-Control: no-store` / `Vary`，浏览器或共享代理可能继续复用开关变更前、甚至属于另一把密钥的列表。

修复：新增 `control.AggregationKeyModels`，直接枚举已启用调度组并生成逻辑条目，实时目录只用于补充能力字段，不再决定模型是否存在；真实供应商授权仍按成员过滤。`/v1/models` 现在始终返回 `Cache-Control: no-store`，并按 `Authorization` / `X-Api-Key` 变化。

验证：`TestAggregationKeyModelsUsesConfiguredSetWithoutFullCatalog` 覆盖目录只包含一个成员但返回全部两组；`TestAggregationKeyModelsAppliesProviderGrantsWithoutCatalog` 覆盖 provider grant 与 aggregation-only sentinel；`TestAggregationKeyModelsComesFromConfiguredGroups` 覆盖 app 接线；gateway 测试覆盖缓存头。

### 2.25 aggregation-only grant 能列模型但无法解析成员（正确性，已修复）

`aggregation` sentinel 在目录投影中被视为“可遍历全部逻辑组”，但 `Aggregations.Resolve` 仍用真实 provider grant 规则过滤所有成员，结果逻辑模型会出现在 `/v1/models`，实际请求却因成员为空返回 not-found。

修复：只含 `aggregation` sentinel 的 grant 现在允许逻辑组的具体成员通过 Resolve，但仍不允许直接调用真实 provider 模型；混合真实 provider grant 时继续按真实 grant 过滤。

验证：`TestAggregationResolveAggregationOnlyGrantKeepsLogicalMembers` 覆盖 sentinel 保留 qoder/trae 成员，既有 `TestAggregationGrantDoesNotAllowRealProvider` 继续守卫直接访问边界。

### 2.26 WorkBuddy 11102 被误判为请求错误（正确性，已修复）

生产日志中 WorkBuddy 返回 `400`、`code=11102`、`msg=model [...] service info not found`。provider 分类器先按通用 400 归为 `invalid_request`，executor 因 `Failover=false` 只尝试一次就终止；同时顶层 `msg` 没有被通用错误提取器读取，模型身份与上游原因在分类时丢失。

修复：WorkBuddy 现在先解析 envelope，并按已知语义 code 处理，再回退到通用 HTTP 状态：11102 / `service info not found` / `Model unavailable` 归为 `model_not_available`，12153、6004、11128、11148、12001/12002 也各自保持在 auth、rate-limit、invalid-request 的正确分类。provider error 同时保留上游 code。executor 读取顶层 `msg`，并把仍被 hint 标成 invalid_request 的模型缺失错误提升为可 failover 的 model_not_available。该错误会从当前账号剔除具体模型并继续同请求的下一聚合成员，不冷却整个账号；模型级负缓存维持 15 分钟，避免上游继续错误广告该模型时每次刷新后都重复撞同一失效部署。attempt 明细同时记录分类错误码与逻辑模型解析后的真实 route model；新增 045 兼容迁移，可收敛已存在这些列但未记录迁移的预发布数据库。

验证：WorkBuddy `TestErrorMapping` 覆盖 11102；executor 分类测试覆盖错误 hint 覆盖；`TestAggregateStreamFailsOverWorkBuddyModelUnavailable` 覆盖 WorkBuddy 首成员失败、模型剔除、跨供应商第二成员成功和 attempt 状态。`TestClassifyProductionErrorTaxonomyMatrix` 同时锁定 11102、Trae 4008/4011、敏感内容、工具序列和 session-dead，防止错误种类互相串线。

### 2.27 GROUP_CLOSED 被误报为目录解码错误（正确性，已修复）

生产日志中的 `vanyo 福利` 自定义账号返回 HTTP 200 错误信封 `code=GROUP_CLOSED`，但目录解析器只尝试解析 `data[]`，最终把上游真实状态伪装成 `json: cannot unmarshal object`。同时该状态若以通用 400 返回，会被 custom classifier 归为 `invalid_request`，导致跨供应商聚合不再尝试后续成员。

修复：custom 目录解析器识别顶层/嵌套错误信封并转成带 code 的 `providers.Error`；`GROUP_CLOSED` / 分组未到开启时间统一归类为可 failover 的 `unavailable`，运行时日志记录 `stage=provider`、上游 code 和 message，不再误标 `stage=decode`。同时按账号合并并发目录刷新，避免启动时 RefreshAll、强制 L0 和周期 refresher 把同一次失败累计成多个 consecutive failure。

验证：`TestParseCatalogJSONSurfacesProviderErrorEnvelope`、`TestClassify` 的 GROUP_CLOSED 分支、`TestCatalogErrorLogPreservesProviderEnvelope`、`TestConcurrentCatalogRefreshesCoalescePerAccount`，以及 custom/runtime/executor 全量测试和 race 测试通过。

### 2.28 无凭证时认证 fail-open（安全，已修复）

`auth.Verifier.Authenticate` 在 `consoleKey == "" && keys == nil` 时返回 `KindNone`，而 `Identity.Console()` 把 `KindNone` 视为 console。虽然正常生产启动会生成控制台密钥，但密钥文件缺失、初始化异常或测试装配错误都可能把 `/api` 暴露为无认证入口。

修复：未配置任何控制台密钥或命名密钥存储时直接拒绝认证，保持 `/api` fail-closed；同时更新 verifier 回归测试。

### 2.29 周期目录刷新绕过账号退避并重复累计失败（正确性/可观测性，已修复）

R25 的并发合并只解决同一时刻的重复请求，但启动后的 `Catalog.RunRefresher` 仍会立即再跑一轮全量刷新；后续周期任务通过全量 L0 回调时也没有检查 `catalogRetryAt`。生产日志因此出现 `GROUP_CLOSED` 在 10 分钟、20 分钟后继续重试，并在第三次失败时误报 `consecutive=3`，看起来像账号/网关又坏了，实际只是上游分组持续关闭。

修复分三层：
1. 启动阶段的所有目录触发（`RefreshAll`、L0 填充和首次请求的 lazy fill）统一走自动语义：同一失败 streak 内只允许一个实际探测，周期 refresher 等待首个 interval，不再立即重复探测。
2. L0 回调和直接 `refreshAccountModels` 都携带 `force` 语义：自动刷新在 `catalogRetryAt` 窗口内跳过，人工/指定账号刷新仍可立即重试；退避状态不会被周期任务或 `RefreshAll` 清零。
3. custom provider 的错误消息只保留解析后的可读 message，日志不再重复嵌入整段 JSON；相同临时故障每小时最多记录一次，`keeps failing` 仅用于认证失效等可操作故障。

验证：`TestCatalogBackgroundRefresherWaitsForInterval`、`TestRefreshAccountCatalogsBulkHonorsFailureBackoff`、`TestParseCatalogJSONSurfacesProviderErrorEnvelope`，以及 control/runtime/custom 定向测试和全量 Go 测试通过。

### 2.30 自适应调度没有利用临期积分信息（调度，已增强）

生产 WorkBuddy 账号中，多个低权重账号仍有大量积分，但部分积分在数日内到期；自适应调度只按错误、延迟和进行中负载打分，低权重账号在低并发时可能长期拿不到流量，积分会被浪费。

修复：自适应候选增加有限的临期积分紧迫度加成。只有 provider 明确上报、在 24 小时内刷新、余额为正且到期日在 14 天内的积分才会获得加成；加成随到期日临近线性上升，未知、过期或陈旧配额不改变权重。基础账号优先级仍然保留，紧急加成不会让无健康数据的账号无限抢占流量，失败仍由现有 failover/cooldown 处理。

验证：`TestAdaptiveQuotaBoostUsesFreshExpiringCredits`、`TestAdaptiveQuotaBoostIgnoresUnknownOrFreeCredits`、`TestAdaptiveScoreWithQuotaBoostIsAdditive`，以及 core route/executor 定向测试。

### 2.31 成功故障转移与临时目录故障的可观测性（可观测性，已修复）

生产容器启动时只出现一次 `GROUP_CLOSED` 目录探测，但旧日志把它显示为 `catalog refresh failed`；同时请求时间线把成功请求里的 `failover` 尝试标成红色终止错误。二者都没有改变路由结果，却会让一次正常的跨供应商切换看起来像网关故障。审计还发现，聚合密钥在聚合回调缺失时会回退到原始供应商目录，违反“只暴露调度组逻辑模型”的契约。

修复：聚合密钥的 `/v1/models` 在回调缺失时失败关闭为空列表，绝不回退原始目录；成功请求的 `failover` 尝试统一显示为 warning；`GROUP_CLOSED` 目录探测日志标记为 `catalog refresh deferred`，但健康状态、退避和 failover 行为保持不变。

验证：`TestHandleModelsAggregationKeyWithoutCallbackFailsClosed`、`TestCatalogErrorLogPreservesProviderEnvelope`、前端 build/lint/test，以及全量 `go test ./...`、`go vet ./...` 和 executor/gateway/runtime race 测试。

### 2.32 WorkBuddy global 的默认签到时间污染 provider policy（启动正确性，已修复）

WorkBuddy global 不支持签到，但账号会保存默认 `WorkBuddyCheckinTime`；启动迁移把它复制进 provider policy 后再做规范化，导致 `SeedMissing` 返回 `check-in is not available`，每次启动都打印一条误导性错误并跳过该组策略。

修复：只有 provider/region 支持签到时才把账号签到时间迁移到 provider policy；支持的 CN 策略仍保留原时间，不支持的 global 策略不再携带该字段。

验证：`TestProviderSettingsSeedMissingSkipsUnsupportedCheckinTime` 覆盖 global 跳过与 CN 保留，control 定向测试通过。

### 2.33 模型剔除日志被误读为终止错误（可观测性，已修复）

WorkBuddy global 会先广告 `DeepSeek-V4.1-Flash`，实际聊天接口返回 `11102 service info not found`；执行器正确地把该模型从账号剔除并继续下一个成员，但日志文案仍以 `model route account failure` 开头，容易被当成整次请求失败。

修复：改为 `model route account unavailable`，明确这是单账号/单模型的失败转移决策；模型负缓存、请求级 failover 和最终错误分类保持不变。

验证：既有 `TestAggregateStreamFailsOverWorkBuddyModelUnavailable` 覆盖 11102 剔除、跨成员成功和 attempt 状态；本次修改后的全量 Go 测试与 CI 通过。

### 2.34 生产工具链与前端/worker 依赖存在可达漏洞（安全，已修复）

初始安全扫描使用 Go 1.26.0 与 golang.org/x/net v0.56.0，govulncheck 在生产调用路径上报告 32 个可达标准库漏洞（含 HTTP 请求走私、TLS、x509、MaxBytesReader 竞争等）；worker 的 undici 6.21.2 命中高危资源耗尽、请求走私和 TLS 校验绕过问题，前端依赖也有 Vite/React Router 高危公告。

修复：go.mod 与 Docker builder 固定到 Go 1.26.12，x/net 升到 v0.64.0；worker 升到 undici 6.29.2，前端安全更新落到 React Router 7.18.8、Vite 8.4.5 及对应 lockfile。CI 新增 staticcheck、Go govulncheck、worker npm audit、前端 npm audit，防止工具链或依赖问题再次无感进入生产。

验证：govulncheck ./... 输出 No vulnerabilities found；worker/frontend 的 npm audit 均为 0；全量 go test -race -count=1 ./...、前端测试/lint/build/sync 和 worker 测试通过。

### 2.35 WorkBuddy 签到“HTTP 成功但状态未确认”与旧积分缓存（正确性，已修复）

WorkBuddy 签到此前只要 claim 接口返回 code 0 就记录成功；同时额度读取有 15 秒缓存，签到后紧接着的刷新可能继续显示签到前余额，造成“签到成功/积分未变”的假象。

修复：签到成功后重新读取 today_checked_in，上游明确仍为 false 时返回可重试错误；状态读取不可用时返回 unknown，不落假成功，并交给后续同步复核。成功 claim 主动失效该账号的 billing cache，确保后续额度刷新读取签到后的真实余额。

验证：TestCheckinQueriesActivityStatusBeforeClaimAndVerifiesAfter、TestCheckinRejectedWhenUpstreamStillReportsUnchecked、TestCheckinSuccessInvalidatesPreClaimBillingCache 及 WorkBuddy/executor/runtime/control race 测试通过。

### 2.36 账号级聚合成员曾用过期账号白名单校验（聚合正确性，已修正）

运行时 `store.List` 会把 provider policy 覆盖到账号的有效模型集合，但聚合校验此前读取原始账号行，导致旧版遗留白名单可能拒绝 provider policy 已允许的模型，预览与真实路由不一致。

修复：账号级聚合成员统一校验有效的 provider policy；原始账号行只用于身份、区域和账号存在性检查，不再把已失效的遗留模型集合带入路由校验。

验证：`TestValidateAggregationPinnedMemberUsesEffectiveProviderPolicy` 覆盖遗留账号白名单与有效 provider policy 冲突时的行为。

### 2.37 工程校验与 CI 漂移（工程质量，已修复）

文档要求 staticcheck clean，但实际工作树仍有 ST1005 和 U1000；CI 又没有执行静态检查和漏洞扫描，导致此类问题不会被发布门禁发现。

修复：修正 updater 错误文案和未使用包装函数，加入文档/贡献者验证命令，并把固定版本的 staticcheck、govulncheck 及两端 npm audit 放入 CI。

验证：本地 staticcheck ./...、go vet ./...、go test ./...、gofmt -l cmd internal、双语 changelog 校验及全量 race 测试通过。

### 2.38 聚合路由成员身份、预算与失败记账（路由正确性，已修复）

问题：聚合成员归一化可能误改组织级模型名、空 provider 会落到 Qoder；同一账号有多个成员时，重试预算按账号计数且失败后重新解析成员，导致优先级漂移、第二成员不可达或重复尝试失败模型。

修复：按原始 provider/region 解析前缀后再规范化 family/region，拒绝空 provider；按具体 `(account, member)` 计算尝试预算；请求内记录已尝试成员并在派发前快照实际模型、优先级；同账号仍有其他可用成员时保留账号，否则排除账号。

验证：`TestAggregateSameAccountTriesSecondMemberWithinBudget`、`TestAggregatePriorityFailureUsesAttemptedMemberTier`、`TestAggregateChatFailsOverAcrossMembersOnOneAccount`、`TestNormalizeAggregationMembersPreservesNativeModelNamespaces`、`TestNormalizeAggregationMembersRejectsMissingProvider`。

### 2.39 免费模型额度豁免与保守定价解析（路由正确性，已修复）

问题：配额耗尽或账号级 quota 冷却会错误阻断已确认零价模型；负价格或显式正价字段可能被误判为免费。

修复：只对目录确认的 `FreeModels` 在 quota 冷却下放行，付费模型仍被拦截；Qoder、QwenWork、Trae 只把权威零价字段解析为免费，未知/缺失定价保持保守。

验证：`free_model_quota_test.go`、`TestModelInfosDerivesFreeOnlyFromAuthoritativeZeroPrice`、`TestMergeCatalogFreeModelsDedupesSpellings` 及 executor 全量测试。

### 2.40 签到确认、真实积分与冷却隔离（签到正确性，已修复）

问题：CodeArts 确认接口的 404/失败可能被报告为成功；WorkBuddy 缺少 `today_checked_in` 会被当成未签到；签到成功后可能误清额度或模型冷却，旧计费读取还可能回写签到前缓存。

修复：CodeArts 区分缺少 confirm 接口与 `benefit/campaign/credit not found`；WorkBuddy 缺少今日标志时状态返回 unknown，claim 后必须由上游明确 true 验证；成功签到只清认证冷却并刷新真实额度，计费缓存使用 generation fence 防止旧请求回写。

验证：`TestCheckinConfirmBenefitNotFoundIsNotSuccess`、`TestCheckinStatusMissingTodayFlagIsUnknown`、`TestCheckinMissingTodayFlagClaimsAndRequiresExplicitVerification`、`TestBillingCacheInvalidationFencesInflightWrite`、runtime 冷却隔离测试。

### 2.41 目录刷新扇出合并（性能/可靠性，已修复）

问题：目录刷新期间每个请求都可能启动等待同一 leader 的 goroutine，增加热路径调度和等待开销。

修复：在 Manager 层合并自动目录刷新扇出，首个刷新结束前后续自动触发直接复用当前结果；人工/强制刷新仍保持独立语义。

验证：`TestEnsureModelCatalogsCoalescesConcurrentAutomaticPasses` 及 runtime 目录退避测试。

### 2.42 固定版本发布、更新与回滚能力协商（更新可靠性，已修复）

问题：固定版本刷新缺少构建时间保护，发布构建标记可能污染 changelog 归档，旧宿主机更新器可能展示不可执行的回滚入口。

修复：Release 写入 SHA/构建时间标记，更新检查拒绝用更旧构建覆盖新构建；发布前校验 updater SHA256 manifest；归档解析剥离私有构建注释；回滚要求宿主机更新器显式声明 `allow_downgrade`，控制台据此禁用不支持的回滚并提示升级更新器。

验证：`TestSelectLatestReleaseDoesNotDowngradeNewerFixedBuild`、`python scripts/release-notes.py self-test`、updater/update 测试、前端测试与 build/sync。
### 2.43 控制台目录老化与空闲自检（目录新鲜度/低耗验证，已修复）

问题：池级目录读取只对“缺失”快照触发后台补齐，已存在但超过 5 分钟 TTL 的目录在没有网关流量时不会刷新；单账号读取遇到缺失目录时同步等待上游 `/models`，慢供应商会卡住弹窗。另无空闲期低成本自测，长时间无请求时协议/路由问题只能等真实用户触发。

修复：控制台池级与单账号读取把缺失或老化 L0 合并为后台补齐并立即返回已有投影；首次缺失 L0 最初保持同步错误可见，后续目录读取策略按 §2.60 调整为后台补齐，并通过 `catalog_refreshing` / `CatalogStatus` 呈现结果。新增默认开启的空闲自检：30 分钟无推理流量后，每小时最多一次、每天最多 24 次，只发单 token、关闭推理的非流式探测；优先已确认免费模型，付费回退显式 opt-in；有真实请求在途时跳过，且不写冷却、不写请求日志、不移动轮询游标。

验证：`TestCatalogAccountGetSchedulesAgedL0WithoutBlocking`、`TestCatalogAccountGetMissingL0FailsInBackgroundWithoutBlocking`、`TestCatalogPoolGetRefreshesStaleL0WithoutBlocking`、`TestIdleSelfTestWaitsForIdleAndRespectsDailyBudget`、`TestIdleSelfTestSkipsWhileRequestInFlight`、`TestIdleProbeCandidatesPreferConfirmedFreeModelsThroughQuotaCooldown`、`TestProbeIdleCandidateUsesMinimalRequestAndDoesNotCoolAccount`、`TestInferenceHandlersInvokeOnRequestHook`；`go test ./...`、关键包 `-race`、前端测试/lint/build/sync 通过。

### 2.44 生产 v0.8.20 固定版本刷新与备份验收

问题：GHCR 首次拉取新 digest 与 GitHub updater 资产下载可能持续数分钟，15 分钟准备窗口在网络恢复后仍可能提前失败；仅看镜像 ID 不足以识别同标签刷新后的真实 digest。

处理：升级前执行 `sqlite3.backup` 生成一致性快照，校验 `PRAGMA integrity_check=ok` 与 SHA-256；按 Release checksum manifest 校验并替换宿主机 updater；镜像拉取完成后使用已校验本地镜像执行 updater `Apply`，保留健康检查失败自动回滚与 `allow_downgrade` 能力。生产 Compose 增加空闲自检配置，v0.8.20 容器启动后确认配置生效。

验证：2026-12-23 通过 Codex 内置浏览器读取生产 `/health` 与 `/ready`，均报告版本 `v0.8.20`、commit `84be412b245834de9df1adf2af1e3ac9b1612354`，ready 为 true。此前执行的数据库备份与完整性校验、同版本刷新和 updater 成功状态仍有记录。真实故障回滚未在本轮执行，详见 §5。

### 2.45 空闲自检首次真实运行结果与边界

生产 `v0.8.20` 启动后按配置等待 30 分钟静默窗口，并在 UTC `2026-12-22T17:01:51Z` 发出首个空闲探测：

- 模型：`hy4flash-free`
- Provider：`workbuddy`
- 免费确认：`free=true`
- 单次请求结果：上游返回 `429 / code=6004`，网关记录 `ok=false`，没有伪造成功。
- 网关侧副作用检查：WorkBuddy 账号额度快照与 `fetched_at` 未被探测改写；未发现该探针写入账号级或模型级冷却。
- 生产更新器状态仍为 `succeeded`，容器仍为 healthy，`/health` 与 `/ready` 均为 200。

该结果证明空闲自检确实会走真实路由并记录真实上游结果；`429` 属于上游返回，不是目录或本地健康失败。目录侧 `custom` 仍显示既有的 `GROUP_CLOSED`（API Key 分组关闭时段）陈旧标记；`codearts`、`deveco`、`trae`、`workbuddy` 目录为 fresh。

### 2.46 中文中转站 GB18030 错误信封误判（供应商分类，已修复）

问题：生产 `custom` 账号的 `GROUP_CLOSED` 响应常为 GB18030/GBK 编码。原目录解析在 UTF-8 解码失败后直接返回 `json: cannot unmarshal ...`，错误分类器也按乱码文本判断，导致上游“分组未开启时间”被误报为本地 JSON 或请求错误。

修复：新增共享的 `providers.NormalizeJSONBody`，先剥离 UTF-8 BOM；合法 UTF-8 原样返回；非 UTF-8 仅在 GB18030 解码干净且无 U+FFFD 替换字符时转换；否则保留原始字节。custom 目录抓取与错误分类都先经过该规范化，真实 `GROUP_CLOSED` 仍归类为可故障转移的 provider unavailable。

验证：`TestNormalizeJSONBodyKeepsUTF8AndStripsBOM`、`TestNormalizeJSONBodyDecodesGB18030`、`TestNormalizeJSONBodyReturnsUndecodableBytes`、`TestParseCatalogJSONAcceptsGB18030ProviderEnvelope`；provider/custom 定向测试、`go vet ./...`、`staticcheck ./...` 通过。

### 2.47 `auto` 路由绕过模型白名单并丢失原生映射（路由正确性，已修复）

`routeModel("auto")` 会得到空路由名，账号模型限制判断因此提前放行；派发时受限账号还可能取目录第一项，忽略 `EnabledModels` 和 public→native 映射。修复后，受限账号只会从其可路由的启用模型中选择，并保留原生模型 ID；非受限账号原有的 `auto` 选择语义保持不变。

验证：`TestRestrictedAutoOnlySelectsEnabledRoutableModel` 与 `TestAutoModelUsesConcreteModelWhenAccountCannotAutoSelect`。

### 2.48 免费模型在 Pool 放行后仍被 executor 的 Retry-After 拦截（路由正确性，已修复）

Pool 已允许已确认免费的模型穿过账号级 quota cooldown，但 `RetryAfter` 仍返回付费请求产生的账号冷却时间，`ChatExecutor.pick` 随后把可用免费路由转换为 429。现在 Retry-After 只忽略 quota-only 账号冷却，模型级冷却、网关故障和可用时段限制继续生效。

验证：`TestPickRouteFreeModelSurvivesAccountQuotaCooldown` 覆盖 Pool、Retry-After 与 executor pick。

### 2.49 force-ready 改写上游额度事实，Qoder 附加额度可能被丢弃（数据正确性，已修复）

force-ready 以前直接改写 `Exceeded`、`Remaining` 和 `Percentage`，再把伪造值写入 SQLite 和 quota 事件。现在只有路由池使用 fail-open 的额度投影，持久化、事件和控制台仍保留上游快照。另将 Qoder `HasAddOn` / `HasResourcePackage` 视作桶存在标记，即使余额为零也持久化其真实状态。

验证：`TestPersistQuotaForceReadyKeepsUpstreamFacts` 覆盖池、SQLite、控制台、事件和路由；`TestFetchProviderQuotaPersistsQoderAuxiliaryBuckets` 覆盖两种附加桶的正值与零值。

### 2.50 quota cooldown 恢复接受过期或无法确认用途的额度包（路由正确性，已修复）

当 provider 未给聚合 Windows、只给 packages 时，原恢复判据只看 `Remain > 0`，未检查 `scope`、`unit` 和有效期，过期或非积分资源也可能解除账号级 quota cooldown。现在 package-only 分支只接受明确属于账号 FEFO、以 `credits` 计价且未过期的额度包，兼容历史空单位；Windows 存在时仍以 provider aggregate window 为权威证据。

验证：`TestQuotaInfoShowsCapacity` 覆盖过期包、未知 scope、非 credit 单位和有效/混合额度包。

### 2.51 上游“已签到”状态同步伪造实际签到时间（签到正确性，已修复）

只读 `CheckinStatus` 返回 `already` 且本地无当天记录时，原逻辑把探测时间写进 `LastCheckinAt`，与独立的 `LastCheckinSyncedAt` 混淆。现在状态同步只写状态、来源和同步时间，真实 claim 仍写实际签到时间，也不会覆盖历史 claim 时间。

验证：`TestSyncCheckinStatusAlreadyDoesNotInventCheckinAt`、`TestSyncCheckinStatusAlreadyPreservesPreviousLocalCheckinAt` 和真实 claim 时间断言。

### 2.52 明确 `model_not_found` 被当成不可重试的普通 404（路由正确性，已修复）

模型不存在的上游错误会被通用 4xx 规则分类为 `invalid_request`，导致映射模型无法继续 failover。现在只将明确的 `model_not_found` 代码或清晰文本归为 `model_not_available`，裸 404 仍保持不可重试，避免把任意路径错误升级成模型故障。

验证：`TestClassifyExplicitModelNotFoundAllowsFailover` 与 `TestClassifyBare4xxIsInvalidRequestWithoutFailover`。

### 2.53 受限 `auto` 只检查首个启用成员，忽略其他健康成员（路由正确性，已修复）

受限 `auto` 先解析 `EnabledModels` 中的第一个目录成员，随后该成员的模型级冷却会把整个账号排除，即使后续启用成员仍可服务。修复后 `auto` 逐个选择未冷却的启用成员；当全部成员都冷却时，Pool 使用最早到期时间作为重试提示。

验证：`TestRestrictedAutoOnlySelectsEnabledRoutableModel`、`TestRestrictedAutoUsesShortestModelCooldownWhenAllEnabledModelsAreDown`。

### 2.54 受限 `auto` 无法在额度冷却时选择确认免费的成员（路由正确性，已修复）

额度门按字面 `auto` 计算时没有匹配 `FreeModels`，同时上游派发也可能选择白名单里的付费成员，造成“免费成员可用但请求仍报额度不足”。修复后，仅当账号额度已耗尽或处于额度冷却时，路由可把受限 `auto` 解析到未模型冷却的确认免费成员，并在派发时使用该模型的原生 ID。

验证：`TestRestrictedAutoChoosesConfirmedFreeModelDuringQuotaCooldown` 同时覆盖 Pool、`RetryAfter` 和 executor pick。

### 2.55 上游状态同步已确认签到后仍会被定时任务再次 claim（签到正确性，已修复）

为避免伪造 `LastCheckinAt`，状态同步改为记录独立 `LastCheckinSyncedAt`，但定时调度只检查真实 claim 时间。上游当天返回 `already` 后，自动签到仍会重复请求，并可能再次写入本地 claim 时间。修复后，当天、来源为 upstream 的 `already` 同时阻止定时与非强制手动 claim；用户显式 force 仍可触发。

验证：`TestCheckinScheduleUsesUpstreamAlreadySyncWithoutClaimTimestamp`、`TestCheckinAlreadyConfirmedByStatusSyncDoesNotClaimAgain`。

### 2.56 账号 Probe 并发结果可能逆序覆盖较新的健康状态（运行时正确性，已修复）

自动恢复 Probe 和手动/启动刷新可能并发运行，较早开始的旧错误可在新 Probe 成功后返回并把账号重新标成不可用。现在同一账号的 `refreshInProcess` 流程经可取消的单账号 gate 串行，写回前检查 generation；Stop、Delete、Restart 使旧结果失效。每轮自动恢复仍限量并退避，认证失败不自动晋升为 ready。

验证：`TestInProcessProbeGateSerializesOldAutomaticFailureBeforeManualSuccess`、`TestAutomaticRecoverySkipsProbeAfterManualRestoresReadyAccount`、`TestInProcessProbeCanceledWhileWaitingDoesNotProbe`、`TestInProcessProbeResultIsFencedAfterStopAndRestart`，另有 runtime race 测试。

### 2.57 sticky 容量逃逸跨供应商区域且 Acquire 竞态会消耗 attempt（路由正确性，已修复）

会话粘性绑定账号饱和时，原逃逸查询从所有 provider/region 查容量，可能把 Qoder global 请求交给 Qoder CN。另一个请求在选号后抢先占满最后并发槽位时，Acquire 失败路径会先排除账号并消耗 attempt，最后落到无账号错误。修复后容量逃逸只检查绑定的 provider/region；冷却逃逸保持同 region。候选选择改为先检查 Pool.Acquire，只有成功占槽才提交 attempt、会话逃逸统计和路由状态。

验证：`TestChatNonStreamSessionAffinityCapacityStaysInProviderRegion`、`TestChatNonStreamSessionAffinityCooldownEscapeStaysInRegion`、`TestRouteLoopAcquireRaceReturnsCapacityWithoutConsumingAttempt`。quota 逃逸继续遵守既有 aggregate/bare-route 策略。

### 2.58 多行 SSE data 被逐行消费，首事件 failover 与网关统计可能漏报（协议正确性，已修复）

SSE 允许同一事件的 JSON 分散在多条 `data:` 中。首事件 Probe 原先读取第一条 data 就返回，OpenAI relay 逐行做 usage、finish reason 与工具参数处理，原生 Anthropic relay 也逐行观察。结果是跨行 quota/error 可能被当正常流，跨行 usage、stop reason 和 tool call 可能丢失。现在三处都按空行边界合并完整 frame；有效多行 JSON 只解析一次，普通单行事件保持原热路径，无需改写时原样透传。错误分类同时改为强错误信号优先，并忽略值为 `null` 的 `error/code/kind` 字段。

验证：`TestProbeStreamBodyInlineClassifiesMultilineErrorData`、`TestChatStreamProxyFailsOverMultilineErrorData`、`TestRelayOpenAIStreamCollectsMultilineUsageAndFinishReason`、`TestRelayOpenAIStreamNormalizesMultilineToolCallFrame`、`TestRelayOpenAIStreamClassifiesMultilineErrorPayload`、`TestRelayNativeAnthropicStreamCollectsMultilineUsageAndStop`、`TestRelayNativeAnthropicStreamClassifiesMultilineError`、`TestClassifyStreamSSEErrorPrioritizesStrongSignals`；`go test ./...`、定向 race 与 `go vet ./internal/executor ./internal/gateway` 通过。`BenchmarkRelayOpenAIStream` 保持约 0.20 ms / 57.5 KB / 453 allocs。

### 2.59 健康额度不刷新、签到后 quota 乱序与状态覆盖（配额/签到正确性，已修复）

非 exhausted 的 quota 快照此前不会进入维护刷新，上游余额耗尽后仍可能被当成健康账号。Qoder 签到后的强制额度读取又绕过普通 quota gate，旧的普通采样可能晚到覆盖新增积分。只读签到状态还存在最后一个读取后的竞态窗口，旧 pending 可覆盖刚刚完成的真实 claim。现在健康快照每 30 分钟复验，签到强制读取进入同一 quota gate，真实 claim 通过 check-in epoch 和短提交临界区阻止旧状态回写。

验证：`TestRefreshStaleQuotaRefreshesOldHealthySnapshot`、`TestForcedCheckinQuotaWaitsForQuotaGate`、`TestForcedCheckinQuotaCancellationDoesNotProbe`、`TestCheckinStatusCannotOverwriteClaimAfterLastRead`；runtime/control 全包测试、定向 race 和 `go vet` 通过。

### 2.60 冷目录阻塞控制台且版本提升期间旧目录被打成新版本（目录正确性，已修复）

无 L0 的首次账号目录读取会同步访问上游，并使用强制刷新绕过失败退避，持续失败时会拖慢每次读取。目录刷新又在请求返回后重新读取 versionfeed，刷新期间版本提升会让旧目录被标成新版本并跳过下一轮更新。现在普通读取统一走后台 coalesced fill，失败进入 retry gate 并在 Status 暴露；目录按请求开始时的客户端版本打戳，期间出现或变化的新版本会让结果保持 stale。

验证：`TestCatalogAccountGetMissingL0FailsInBackgroundWithoutBlocking`、`TestCatalogRefreshStampsVersionSelectedBeforeUpstreamCall`、`TestCatalogIdentityStaleWhenLiveVersionAppearedAfterStamp`；control/runtime 全包测试与定向 race 通过。

### 2.61 明确聚合窗口与额度包的恢复优先语义（配额契约，已验证）

Quota 恢复曾用“每个 package 都是有效 account-fefo credits”描述所有 provider，但实际 provider 契约不同：QwenWork 的 windows 从活跃 wallet rows 聚合、packages 保留逐钱包详情；MiniMaxCode 的 window 来自会员总余额，credit details 是 best-effort 的到期明细。现在文档和回归矩阵明确 Windows 存在时以 provider 聚合窗口作为权威容量证据，Packages 只在没有 Windows 时参与恢复，并要求 account-fefo、`credits` 单位（兼容历史空单位）和有效期。

验证：`TestQuotaInfoShowsCapacity` 覆盖有效窗口/包、冲突明细、仅包、过期包、未知 scope 和非 credits 单位。该优先关系来自当前 adapter 构造代码；生产上游若在会员余额与明细余额冲突时具有不同实时语义，仍需脱敏真实 payload 验证。

### 2.62 聚合目录成员快照可能落后于当前文档（目录正确性，已修复）

运行时按聚合 document 编译当前可达成员，目录投影此前却在 `Members` 非空时优先使用数据库快照。嵌套聚合更新后，外层快照可能仍指向旧成员，导致普通目录隐藏错误模型、聚合能力来自错误成员，API key 的 provider grant 也可能漏掉文档实际可达的成员。现在 document 非空时统一调用 `route.CollectPipeline`，只有 document 为空的旧式聚合读取持久化 `Members`；文档解析失败时不回退到过期快照。聚合 reasoning options 只保留所有已解析成员共同支持的等级，数值 override 维持现有契约。

验证：`TestMergeAggregationModelsUsesDocumentInsteadOfStaleMembers` 覆盖嵌套文档与外层快照冲突，另有 document-only、API key grant、无效文档和 reasoning 交集测试；`go test ./...`、`go test -race ./internal/control`、`go vet ./internal/control` 通过。

### 2.63 固定版本刷新后 release target metadata 未同步（发布正确性，已修复）

`v0.8.20` refresh 已移动 tag 并写入新的 build SHA/time marker，但 GitHub Release 的 `targetCommitish` 仍指向旧 commit。updater 以 release body marker 为更新信号，因此不会破坏这次刷新；release metadata 仍应与 tag 对齐。已将 `v0.8.20` 的 target 更新到本次 `main` commit，并调整 workflow 在每次发布时把同一 SHA 传给 `gh release edit --target`。

验证：历史 refresh workflow `51268218992` 曾将 release 指向 `6a0c258a`。随后 run `51282862565` 成功刷新固定版本；截至 2026-12-23，tag、release target 和 build marker 指向 `84be412b245834de9df1adf2af1e3ac9b1612354`，7 个 updater 资产已上传，build time 为 `2026-12-23T08:07:19Z`。

### 2.64 控制台读取未填充无时间戳的历史目录（目录新鲜度，已修复）

控制台目录投影会把有内容但 `ModelsAt` 为零的历史 L0 视为 legacy ready，普通读取不安排刷新。推理请求和启动扫描仍会尝试更新，但在自动周期刷新关闭、启动探测失败且无网关流量时，控制台本身无法恢复该目录。现在 TTL 启用时将零时间戳作为未知新鲜度处理，使用已有的非阻塞、去重和失败退避流程安排后台刷新，同时立即返回当前投影。

验证：`TestCatalogAccountGetSchedulesPopulatedLegacyL0WithoutTimestamp` 覆盖控制台账户目录正常入口并确认回调非强制；`TestCatalogLazyPoolGetDoesNotBlockOnMissingL0` 将 ready fixture 显式设为新鲜；`go test ./internal/control` 通过。

### 2.65 TLS 证书校验失败被包装成可重试传输错误（路由正确性，已修复）

`net/http` 将 x509 证书校验失败放进 `*url.Error`；原分类顺序先命中通用传输故障分支，误报 `upstream_unreachable` 并轮询其他账号。证书信任或主机名校验失败由本机共享信任库决定，换账号不能修复。现在先识别 TLS verify error，返回 `tls_verify_failed` 且不 failover；其他连接重置和握手超时仍可跨账号尝试。

验证：`TestClassifyErrorRealHTTPX509VerifyIsTerminal` 覆盖 `http.Client` 返回的真实 `*url.Error`，`TestChatNonStreamTLSVerifyTriesOnlyOneAccount` 覆盖 executor 只记录一次 attempt；`go test ./internal/executor` 通过。

### 2.66 非流式最后一次上游尝试不受 route wall-clock 约束（路由可靠性，已修复）

route wall-clock 之前只在选择账号和判断 failover 时检查，最后一次已启动的非流式请求仍可能等待自身的 15 分钟 timeout。现在 worker 和 in-process attempts 从整条 route 的 deadline context 派生，并返回独立 `route_deadline` 分类，不写账号冷却。

验证：`TestChatNonStreamRouteDeadlineCancelsAttemptWithoutCoolingAccount` 用阻塞 in-process adapter 验证在途取消、错误分类和冷却时钟不变。

### 2.67 旧额度探测清除探测期间新写入的额度冷却（配额正确性，已修复）

同账号 quota gate 只串行化 quota fetch，不能阻止聊天请求写入新的 upstream quota cooldown。之前较早启动的正余额 probe 可在完成后清除该新冷却。Pool 现在为 quota cooldown 写入维护专用 generation，probe 在网络调用前采样，并在同一个 Pool lock 内进行 generation 比对和 cooldown 清除。

验证：`TestPositiveQuotaProbeCannotClearNewerQuotaCooldown` 验证旧正样本保留新冷却，后续正样本能够解除原有冷却。

### 2.68 严格 Native Responses 过滤丢失聚合尝试预算（路由正确性，已修复）

Native Responses 能力过滤原先用账号数量覆盖聚合预算，导致 `AllowFallbacks=false` 和 `MaxAttempts` 语义丢失，也可能限制同账号多个可路由成员。当前重新依据 immutable AggregatePlan 与过滤后的候选计算 `(account, member)` budget 和 priority tier。

验证：`TestNativeResponsesRequiredHonorsAggregateFallbackAndAttemptLimits`、`TestNativeResponsesRequiredCanRetryAnotherMemberOnSameAccount`。

### 2.69 aggregation-only key 拒绝带斜杠的逻辑模型 ID（兼容性，已修复）

aggregation-only request 在读取逻辑模型之前先按 `/` 识别 provider prefix，合法 ID 如 `workbuddy/team-model` 被拒绝。现在按 key contract 先执行精确 aggregation resolver，命中后按逻辑模型 route。

验证：`TestPrepareAggregationOnlyKeyAcceptsSlashLogicalID`。

### 2.70 显式声明的 `auto` 模型从目录消失（目录正确性，已修复）

`Pool.MergeCatalog` 无条件跳过 canonical `auto`，与 `AccountModelID` 对已声明 literal auto 的路由行为冲突。现在保留 `PublicModel=auto` 的真实声明，普通 `DisplayName=Auto` 不构成模型 declaration，且不将 `auto` 放入 `FreeModels`。

验证：`TestMergeCatalogPreservesOnlyDeclaredAutoModel`。

### 2.71 SSE message heartbeat 被首帧探测误判成上游错误（协议正确性，已修复）

缺少 `choices` 的 `type=message` keepalive 可能命中弱 top-level message 错误判断，并在 header commit 前产生 502。现在明确排除此 heartbeat 形状，同时保留 `event:error`、status、code 与结构化错误判定。

验证：`TestProbeFrameFailurePreservesMessageHeartbeat` 和现有 multiline event failover 测试。

### 2.72 旧 `/checkins` 地址无法进入 SPA 重定向（兼容性，已修复）

前端仍将 `/checkins` 重定向到 `/accounts`，但 server SPA allowlist 曾直接返回 404。当前允许该路径返回 shell，前端执行现有重定向。

验证：`TestConsoleShellIsNoCache` 包含 `/checkins`。

### 2.73 updater 以 liveness 而非 readiness 确认更新（更新可靠性，已修复）

`/health` 只代表进程存活，即使 SQLite 不可用或服务仍处于 maintenance 也会返回 200。Host updater 现在检查 `/ready`、`ready=true` 与目标版本；旧 `--health-url .../health` 参数会映射到 readiness URL。

验证：`TestExecutorRequiresReadinessAfterLivenessSucceeds` 模拟 `/health` 成功而 `/ready` 返回 dependency failure，updater 必须失败并让既有 rollback 路径处理该结果。

### 2.74 受限 `auto` 在 paid quota blocker 下未使用确认免费的成员（路由正确性，已修复）

受限 `auto` 原先只在 `Quota.Exceeded` 或 quota cooldown 且 quota snapshot 非空时选择免费模型。credit/percent floor 和可信 FEFO 包耗尽同样会阻止付费成员，但不会进入该 fallback；Quota 为 nil 的 quota cooldown 也无法识别。现在只在明确付费额度 blocker 下选择 enabled 且目录确认免费的 member，并携带选定 native model 到 dispatch 和 cooldown 记账。未知定价、allowlist 外成员和冷却中的免费模型都不会退回付费候选。

验证：`TestRestrictedAutoChoosesConfirmedFreeModelForPaidQuotaBlocks` 覆盖 exceeded、credit floor、percent floor、FEFO depleted 和 nil quota cooldown；`TestRestrictedAutoNeedsEnabledCatalogConfirmedFreeMember`、`TestRestrictedAutoDoesNotFallBackToPaidWhenFreeMemberIsCooling` 验证拒绝边界。

### 2.75 WorkBuddy 6004 重置窗口被通用上限截短（路由可靠性，已修复）

生产请求记录了 WorkBuddy `6004` 的真实模型级重置时间和仍有余额的账号；旧逻辑把明确 Retry-After 统一压成十分钟，导致窗口内反复尝试同一模型。现在该错误使用单独的有界供应商窗口，Hard 状态不继续指数放大，重启恢复也保留同一语义。

验证：`TestClassifyWorkBuddyResetPreservesAuthoritativeWindow`、`TestHardRateLimitDoesNotEscalateAuthoritativeCooldown`、`TestRestoreClampsRateLimitCooldownAndPreservesOtherKinds`。

### 2.76 晚到流失败误用逻辑聚合模型（路由正确性，已修复）

流式响应在 headers 提交后失败时，网关原先只能拿到公开聚合模型，可能冷却逻辑模型而不是实际成员。`StreamResult` 现在携带 attempted provider model；worker、in-process、Native Responses 和 gateway relay 失败均使用该归因。

验证：aggregate late-stream、in-process stream、Native Responses collection 与 gateway relay 回归测试。

### 2.77 updater 重启生命周期失去可靠性围栏（更新可靠性，已修复）

updater 现在在异步准备/apply 前持久化状态；重启时恢复 host 状态，带备份路径的中断 apply 继续 fail-closed，状态不可写时拒绝新的破坏性操作。应用启动在 HTTP 暴露前恢复 maintenance，并持续重试不可信状态。

验证：`internal/update`、`internal/updater`、`internal/app` 生命周期测试与 race；ambiguous apply 回归验证明确 `ready_to_apply` 时关闭 traffic maintenance，同时保留可重试任务。

### 2.78 账号卡片把模型级旧错误显示为整账号故障（前端语义，已修复）

卡片现在只在账号级冷却或账号故障时使用危险样式。模型级最近错误仅在对应模型仍有活动冷却时显示警告和模型名；冷却结束后隐藏旧错误，避免 WorkBuddy 6004 这类模型级限流长期误导账号状态。

验证：`accountState.test.ts` 的活动模型错误、过期模型错误和账号级错误用例。

### 2.79 updater readiness 与启动恢复互锁（更新可靠性，已修复）

同版本 refresh 的新容器启动时会看到 host updater 仍处于 `recreating/checking`，此前把该状态恢复为 maintenance，导致 `/ready` 永远失败；updater 又在等待 `/ready`，rollback 也会遇到同一问题。直接解除 maintenance 又会同时放行 `/api/*`、`/v1/*`，回滚恢复 SQLite 备份时可能丢失期间接受的写入。现在业务流量门禁 `Maintenance` 与 updater 探测门禁 `UpdateProbe` 分离：apply 全程继续拦截业务流量，仅在启动 health-check/rollback 阶段允许 `/ready` 在 SQLite 依赖校验通过后返回 200。启动监控会继续跟踪终态、`ready_to_apply`、`interrupted`、重启失败、`unknown`、JobID 错配和回滚，空 JobID 的 idle 结束为取消；`image_ready` 纳入活跃状态，终态后的陈旧状态观察被忽略。容器已重建但回滚失败时，updater 保持 `interrupted` 而不是终态 `failed`，避免协调器误放开流量。

验证：`TestRestoreStatusAllowsUpdaterProbeWhileBlockingTraffic`、`TestRestoreStatusHealthCheckFailsClosedOnUpdaterRestart`、`TestRestoreStatusHealthCheckFailsClosedOnRestartFailure`、`TestRestoreStatusHealthCheckCancelsWhenUpdaterBecomesIdle`、`TestRestoreStatusHealthCheckFailsClosedOnMismatchedJobAndRecovers`、`TestRestoreStatusHealthCheckFailsClosedOnUnknownAndKeepsMonitoring`、`TestRestoreStatusRollingBackAllowsProbeThenUnblocksAfterRollback`、`TestRestoreStatusKeepsMaintenanceForImageReadyApply`、`TestObserveAgentStatusKeepsTrafficBlockedAndProbeOpenDuringHealthCheck`、`TestObserveAgentStatusIgnoresStaleActiveStatusAfterTerminal`、`TestReadyProbeAllowsUpdaterProbeWhileTrafficStaysBlocked`、`TestServiceRestoresInterruptedImageReadyApplyAsFailClosed`、`TestServiceKeepsApplyFailClosedWhenRollbackFails`，以及 update/updater/server/app race 与 vet。

### 2.80 固定版本 refresh 覆盖既有发布说明（发布正确性，已修复）

固定版本 `v0.8.20` 多次 refresh 时，release workflow 只提取当前 `changelog/unreleased/` 并替换 GitHub Release body 与 `CHANGELOG.md` 的同版本段落，导致先前 refresh 的用户可见说明丢失。现在 `extract-for-release` 会合并目标版本已归档说明与本次 fragments，对相同 bullet 去重并重新校验双语条目数；新版本、无 fragments 和失败重跑行为保持兼容。

验证：`python scripts/release-notes.py self-test` 覆盖同版本累计与去重；`python scripts/release-notes.py validate` 与 `extract-for-release v0.8.20` 通过。

### 2.81 生产 v0.8.20 readiness 门禁与自动更新验收（生产验收，通过）

2026-12-23（UTC）在生产主机执行托管 prepare/apply，目标提交 `babd2bd277528223bab12623f4298f398b7e5d3b`，镜像 digest `sha256:059c3834f2b2466572645a81c3f565b0102e965e1d79c0c975b8581dee26391a`。实测采样：apply 初期旧容器 `/ready` 与 `/v1/models` 均返回 503；新容器 `checking` 阶段 `/ready` 返回 200（`ready=true, maintenance=true`），同刻 `/v1/models` 仍为 503；updater 进入 `succeeded` 后 `/ready` 返回 200（`maintenance=false`）、`/v1/models` 返回 401（已解除 `service_updating` 门禁而非业务放行遗漏）、`/health` 报告 commit `babd2bd2`、容器 healthy 且 RestartCount=0。apply 前生成的 `/data/backups/qoder-20261223T161013.017296017Z.db`（33.5 MiB）存在，更新后主机只保留 `ghcr.io/guyu233/cli2api:v0.8.20` 一个 cli2api 镜像。

### 2.82 代理 API 密钥轮换部分失败后 worker 密钥不一致（运行时正确性，已修复）

代理 API 密钥轮换按账号逐个重启。若较后的账号启动失败，旧路径只恢复 Manager 与 starter 配置，先前已重启的 worker 仍带新密钥，而控制台密钥持久化尚未提交。现在失败路径恢复旧配置并逆序重启本次已触碰的账号；回滚失败会和原始错误一并返回。`TestReplaceProxyAPIKeyRestoresWorkersAfterPartialRestartFailure` 验证部分失败后全部相关 worker 使用旧密钥。

### 2.83 WorkBuddy 临时上游故障被当成客户端错误（本地修复）

2026-12-29 23:34 UTC 左右的生产 v0.8.23 快照中，最近 24 小时有 8 次 WorkBuddy `11134` 被写成 `invalid_request`，每次只有一次尝试。上游信封标记为 `service_unavailable`，适配器却落入通用 HTTP 400 分支。本地按 `11134` 归为服务暂时不可用并保留原码。回归覆盖聚合路由切换、保留模型目录和重复故障后的模型级冷却。

### 2.84 流式请求在发出响应头前取消被记为错误（本地修复）

同一快照中有两条 `request_canceled` 的最终状态为 `error`。流在发出响应头前失败时，处理器传入通用错误状态，公共日志入口此前只写入取消错误码。现在公共入口依据已分类的取消错误写入 `canceled`，保持请求状态与错误分类一致。

同一时段有 192 次 WorkBuddy `hy4.1-flash-free` 流式响应被记为 `incomplete`。日志显示输出已送达、流已结束并带 `finish_reason=length`，其中 190 次生成 4,096 token，另 2 次生成 64 token。现有记录无法还原客户端声明、模型目录上限和实际发送的上限，4,096 的来源待确认。

本地新增 WorkBuddy 流式诊断字段 `requested_max_output_tokens`、`catalog_max_output_tokens`、`sent_max_output_tokens` 和 `completion_tokens`。前三项的 0 表示该阶段没有正整数上限。部署后可在同一条流式日志中核对实际生成量、上限及终止原因。

### 2.85 WorkBuddy 账号之间覆盖模型能力缓存（本地修复）

同一 WorkBuddy 适配器服务多个账号，原先每次拉取目录都覆盖全局映射。两个账号的同名模型声明不同上限时，先刷新的账号可能使用后刷新账号的限制。本地改为按账号记录目录，并校验目录所属登录用户和域。聊天请求从同一个目录条目取得模型 ID 和能力，迟到的旧刷新也无法覆盖较新的目录。回归测试使用两个目录重现该情形。历史生产请求仍缺少当时的目录值，无法确认这一缺陷是否触发了 4,096 token 截断。

### 2.86 WorkBuddy 并发请求重复刷新目录（本地修复）

目录仍在有效期内却未收录请求模型时，原先每个聊天请求都会重新向上游拉取整份目录。冷缓存下，聊天与后台目录刷新也会并发发起相同请求。现在聊天复用有效目录，同一账号、登录身份和 CLI 版本的并发刷新共享一次上游操作。各调用方独立取消等待，后台和显式刷新仍可更新目录。回归测试覆盖三次未收录的请求产生零次目录调用，以及两个调用分享一次刷新时其中一方取消的结果。

### 2.87 SSE 预检、终止与控制台诊断（本地修复）

只声明助手角色的上游帧会提前结束预检，错过随后出现的可重试错误。预检现在继续等待，并在确认当前流后把原始帧交给转发器。Chat Completions 会先验证上游结束顺序，再发送 `[DONE]`。Chat Completions、Messages、Responses 的兼容流统一拒绝只能补成空对象的截断工具参数。控制台按完整 SSE 事件读取，保留部分回复，并显示错误或停止状态。原始 API 支持用客户端密钥验证实际访问权限，显示 HTTP 状态和请求 ID。

定向回归覆盖角色帧之后的换号、三种兼容协议的截断工具参数、无效终止和上游连接在有效终止后仍然打开。Chromium 通过模拟上游验证多行 SSE、错误帧、提前 EOF 和客户端权限失败。

### 2.88 Legacy Qoder Worker 健康状态绕过 API key（本地修复）

旧版 Qoder Worker 的 /health 在 authOK 之前返回账号标识、登录 URL、错误诊断和模型/目录状态。它绑定在 127.0.0.1，但本机其他进程可直接读取。现在 Worker 先校验 PROXY_API_KEY 再处理 /health；Go WorkerClient 的健康探测、运行时健康状态和登录等待都携带 Worker 密钥。

验证覆盖 Go 健康客户端发送的授权头、登录等待使用的授权头、Node Worker 路由顺序和 Worker 全套测试。此修复保护本机 Worker 诊断；标准审计未使用真实上游账号，未断言设备授权 URL 的具体内容或权限。

### 2.89 SQLite 私有目录权限未强制（本地修复）

生产安全 store 原来以 0700 创建数据目录，但对已有目录不检查权限。数据库打开后还会忽略 chmod 0600 错误。在非文件所有者进程通过组权限读写现有 SQLite 文件时，其他组成员可能读取数据库中的账号和请求元数据。外部 keyring 仍加密提供商凭证和 Responses 状态。

Unix 安全 store 现在将数据目录和数据库收紧到 0700 / 0600，无法设置或复核权限时作为启动错误处理。回归在 Linux 目标上复现 0770 目录并验证目录变为 0700、数据库为 0600。Windows ACL 不由 POSIX mode bits 控制，仍由宿主负责。

### 2.90 跨分片工具名只保留最后一段（本地修复）

兼容流可以将 tool_calls.function.name 分成多个连续的 SSE delta。Chat 累积器和 OpenAI 工具参数归一器之前直接覆盖工具名，因此下游可能只收到最后一个名称分片。Messages 的 content_block_start.name 和 Responses 的 response.output_item.added.item.name 也各自固定为首次已发送名称。

现在工具名合并支持普通增量与累计前缀，并按稳定工具调用 ID 和显式索引关联跨帧片段，后续帧省略 ID 时不会误拆工具调用；同时保留无索引、无 ID 流中的名称差异新调用判定。Anthropic Messages 不会因纯参数增量提前固定工具名，Responses 在完整名称可用后发 response.output_item.added。工具参数现有缓冲和归一行为保持统一。

验证覆盖聚合器、Chat SSE 以及 Messages 与 Responses 兼容流中的普通分片、重复片段、累计前缀、后续帧省略调用 ID、无索引工具调用分离和参数增量延迟声明，并保留现有工具参数、工具名清洗和三种协议测试。

### 2.91 OpenAI 流式拒答文本跨协议转换丢失（本地修复）

OpenAI Chat 的拒答以 choices[].delta.refusal 增量传送。共享流解析结构原来只保留 content、reasoning_content 和工具调用。转换为 Anthropic Messages 或 Responses 时，最终 content_filter 仍被识别，但拒答文本会消失。

现在 Chat、Messages 和 Responses 兼容流共用解码后的拒答增量。Chat 的输出判断将拒答算作可见内容；Messages 把拒答文本作为助手文本事件并返回 stop_reason=refusal；Responses 发出 response.refusal.delta 与 response.refusal.done，在最终输出保留 refusal content part，并返回 response.incomplete。

验证覆盖拆分拒答分片、Chat 原生兼容输出、Messages 文本与终止原因、Responses refusal 事件、完整最终对象和终止事件。

### 2.92 缺少工具调用索引时不同调用被合并（本地修复）

上游同时省略 tool_calls.index 与 tool call ID 时，新名称聚合路径把每个 delta 的数组位置用作永久索引。多个单项帧中的不同工具会被合并，最终把拼接名称和参数交给客户端。

现在保留无索引路径按名称差异判断新调用的既有逻辑；带显式索引的分片仍合并，稳定调用 ID 可关联缺少索引的续帧。

验证覆盖聚合器及 Chat、Messages、Responses 中两个无索引、无 ID 的不同工具调用分离，以及显式索引分片、重复字符、累计前缀和兼容协议回归。

### 2.93 主分支性能门禁使用自身作为基线（本地修复）

CI 的 `push` 事件在当前提交检出后解析 `origin/main`，该远端跟踪引用与待测 `HEAD` 相同。Benchstat 因而对比同一棵树，未能守护主分支相对上一提交的热路径回归。

现在 PR 继续比较目标分支，主分支 push 改用 `HEAD^`；本地运行在 `origin/main` 或 `main` 与 `HEAD` 相同时也回退到第一父提交。显式 `BENCH_BASE` 保持最高优先级。

验证覆盖脚本语法检查和最新 CI 的完整 8 个热点包比较。

### 2.94 Qoder PAT Bridge 代理配置并发读写竞态（本地修复）

`internal/providers/qoder/pat.go` 在缓存 Bridge 锁内读取账号和全局代理设置，然后直接写入 Bridge 的 `ProxyURL`。请求路径同时在 `proxyCtx` 中无锁读取该字段。代理配置刷新与 Qoder 目录、配额、签到或聊天并发时会触发 Go race，并可能读取到不一致的代理字符串。缓存锁还包住了代理配置读取，导致不同账号的 Bridge 获取互相排队。

现在 Bridge 用独立的读写锁保护代理值，缓存条目只串行化同一账号的 PAT/region 替换与代理刷新，SQLite 代理读取发生在全局 Bridge 缓存锁之外。新增 race 回归覆盖并发代理更新与 qauth 请求上下文创建。

核对 [Bifrost transport v2.10.0](https://github.com/maximhq/bifrost/releases/tag/transports/v2.10.0) 的网络配置说明和 [LiteLLM HTTP client 缓存问题](https://github.com/BerriAI/litellm/issues/24929) 后，保留了请求级代理解析和显式生命周期边界，没有把可变代理配置写进共享无锁 client 状态。

### 2.95 Qoder 目录等待忽略调用方截止时间（本地修复）

Qoder PAT Bridge 每隔 50 毫秒轮询目录刷新状态。刷新尚未结束时，其他调用即使超过自身截止时间也会继续等待。刷新失败后，已在等待的请求还可能依次重试同一次上游查询。空目录响应也会覆盖 Bridge 缓存里的上次模型列表。

同一账号的重叠调用现在共享刷新结果。上游刷新使用独立的 30 秒请求时限，每个调用按自己的上下文等待。后台刷新仍向运行时返回空结果，路由所用的上次模型列表会保留。模拟上游与并发回归覆盖等待者超时、发起方取消后其他调用共享上游结果、空目录后的模型解析和下一次刷新。

### 2.96 Responses 流的最终结果与事件索引不一致（本地修复）

Chat 流转为 Responses 时，晚到的推理段会复用推理项 ID 和之前的文本缓冲。拒答先于正文时，消息完成事件会改变内容索引。终止事件另行重建输出数组，可能遗漏分段推理或漏掉流中生成的工具调用 ID。

现在按 `output_index` 保存各项的完成事件，终止响应直接使用这些输出。推理段使用独立 ID，消息按 `content_index` 完成内容，生成的工具调用 ID 在后续事件中一致。文本事件按协议带上空的 `logprobs` 数组。兼容流回归比较完成事件与 `response.completed` 或 `response.incomplete` 的相同项，覆盖晚到推理、拒答和缺少 ID 的工具调用。[OpenAI Responses 事件参考](https://developers.openai.com/api/reference/resources/responses/streaming-events/) · [Python SDK 流式解析](https://github.com/openai/openai-python/blob/main/src/openai/lib/streaming/responses/_responses.py)

### 2.97 兼容入口与控制台丢失模型拒答（本地修复）

非流式 Chat 中间结果缺少 `refusal`，导致旧版 Qoder Worker 和自定义 OpenAI 上游给出说明时，兼容入口仍会返回空正文。Responses 上游转为 Chat 时还会把 `content_filter` 误报成长度限制。控制台试聊把仅含拒答文本的完整 SSE 流显示成中途断开。

现在非流式 Chat 和 Responses 分别保留协议中的拒答字段，Messages 把说明作为助手文本并保留拒答结束状态。Responses 上游的拒答增量可转换为 Chat 和 Messages。控制台通过现有消息气泡显示拒答。模拟上游覆盖分片与单次 JSON 响应，Chromium 回归验证拒答正常展示和真正的中断仍显示提示。 [Chat SDK 消息字段](https://github.com/openai/openai-python/blob/main/src/openai/types/chat/chat_completion_message.py) · [Responses SDK 拒答项](https://github.com/openai/openai-python/blob/main/src/openai/types/responses/response_output_refusal.py) · [Messages SDK 结束原因](https://github.com/anthropics/anthropic-sdk-python/blob/main/src/anthropic/types/stop_reason.py)

### 2.98 跨协议 SSE 截断被误合成为成功（本地修复）

Anthropic 或 Responses 上游在已经发送正文后直接关闭连接时，单跳转换器原来仍会发送一个空的 Chat 终止帧和 `[DONE]`。下游客户端会把供应商断流显示成完整回答，网关也失去中断诊断。

转换器现在必须观察到 `message_stop`、`response.completed` 或 `response.incomplete` 才能生成 Chat 终止帧。正式终止事件之前的 EOF 返回 `io.ErrUnexpectedEOF`，由网关继续按上游流中断记录和返回错误。回归覆盖 Anthropic、Responses 的正文后 EOF，并确认不会写入 `[DONE]`。

## 3. 已确认但本轮未修复（按风险排序）


### 3.1 `checkin_records` 保留期（已修复，原审计结论已过时）

已实现 `PurgeCheckinRecords` 默认 730 天保留并在请求记录器维护循环中每日清理；账号最新签到状态仍保存在账号行中，不受历史明细清理影响。回归测试覆盖默认窗口与保留账号最新状态。

### 3.2 主机端口绑定可由部署环境扩大范围（部署配置，生产覆盖未核验）

跟踪中的 Compose 默认将主机 `127.0.0.1:3010` 映射到容器 `3010`。容器内 `HOST=0.0.0.0` 用于 Docker 网络接口监听，不会单独把主机端口发布到公网。`CLI2API_HOST_BIND` 可以覆盖默认绑定地址，生产主机的环境覆盖未在本地仓库中核验。应用层对控制台无效密钥尝试按直连客户端限流：60 秒内 10 次失败后阻断 60 秒，返回 `429` 和 `Retry-After`；成功认证清除计数。

## 4. 性能基准（本轮）

环境：Windows 11 / amd64，i5-12500，`go test -bench ... -benchmem -count=1`。

| Benchmark | 修改前 | 修改后 |
|---|---|---|
| `BenchmarkRelayOpenAIStream`（201 事件） | 0.77 ms / 290 KB / 4484 allocs | 0.20 ms / 57.5 KB / 453 allocs |
| `BenchmarkConversationIDFromRequestHeaderBigBody`（128 KB，带会话头） | 311 µs / 58,401 B / 29 allocs | 12.3 µs / 32 B / 2 allocs |
| `BenchmarkConversationIDFromRequestBodyAlias`（128 KB，body 别名） | 311 µs（同上路径） | 311 µs（未变，仍需整包解析） |
| `BenchmarkSanitizeChatToolNamesPortable40` | 含 40 个工具数组的重新编码 | 360 µs / 129 KB / 1822 allocs（仅解码） |
| `BenchmarkResponseToolNamesFromBody` → `BenchmarkNativeResponsesToolNames`（120 轮 Codex 形态请求体） | 215 µs / 48 KB / 132 allocs | 13.9 µs / 6.8 KB / 122 allocs |
| `BenchmarkAnthropicStreamConversionLongText`（约 205 KB 文本） | 4.37 ms / 3.59 MB / 6992 allocs | 3.58 ms / 2.68 MB / 6962 allocs |

2026-12-29 在 Windows 11 / amd64、i5-12500 上补充验证叶节点优化。统计时间桶快速索引将 50,000 行 stats 基准的分配从约 662,518 降至约 615,700。FEFO 选择器稳定在 1.44–1.61 µs/op、0 B/op、0 allocs/op。路由扫描基准在多次运行中为 21.7–23.9 µs/op、24 B/op、1 alloc/op，单次延迟受本机负载波动影响，不将其作为稳定的延迟提升结论。控制台按路由加载图标、认证后 shell、英文文案和账号弹窗。此前账号页脚本资源为 1,770,291 B，加入 AppLayout / route 分块、英文文案动态加载及 GSAP 懒加载后，登录页脚本为 684,955 B，账号页脚本为 986,067 B。Playwright 分别验证登录页不加载认证 shell、reduced-motion 下不加载 GSAP、系统动效偏好切换时 reveal 清理、默认中文首屏不加载英文文案与账号弹窗，以及用户触发后的资源加载；页面资源数字按登录和账号路由分别记录。

2026-12-29 对 `core/route` 的 provider / region token 比较增加规范 ASCII 零分配快路径，并合并重复的候选 provider 与 region 扫描。`BenchmarkSelectRoundRobin` 五次为 673–698 ns/op、0 B/op、0 allocs/op。Go 漏洞扫描通过当前 Go 1.26.12 标准库的构建二进制与源码扫描，未发现可达漏洞；首次扫描期间 Go 命令未继承 Git 使用的本地 HTTP 代理，设置进程级 `HTTP_PROXY` / `HTTPS_PROXY` 指向现有 `127.0.0.1:17897` 后扫描完成。

说明：`BenchmarkRelayOpenAIStream` 是唯一在修改前后都存在的基准，因此只有它有同口径的前后对比；会话标识与工具名两项是新增基准，修改前的数值由“同函数走整包解析分支”的对照基准给出（`...BodyAlias` 即为该分支）。

2026-12-23 对当前主线提交 `d1cdace1` 与其父提交 `b4c6310a` 复测路由和流式热点，命令使用 `-run '^$' -bench ... -benchmem -count=3`，下表记录三次中位数。样本中路由基准高约 6%–21%，网关流式基准变化在 4% 以内；分配数相同。该小样本受本机负载影响，作为当前基线记录。

| Benchmark | `b4c6310a` | `d1cdace1` |
|---|---:|---:|
| `BenchmarkPickRouteRoundRobin` | 28.8 µs/op | 32.7 µs/op |
| `BenchmarkPickRoutePreferAccount` | 0.77 µs/op | 0.83 µs/op |
| `BenchmarkPickRouteWeightedRoundRobin` | 30.6 µs/op | 32.4 µs/op |
| `BenchmarkPickRouteAdaptive` | 29.8 µs/op | 36.1 µs/op |
| `BenchmarkRelayOpenAIStream` | 184.9 µs/op | 184.6 µs/op |
| `BenchmarkAnthropicStreamConversion` | 689.4 µs/op | 664.8 µs/op |
| `BenchmarkAnthropicStreamConversionLongText` | 4.21 ms/op | 4.11 ms/op |

## 5. 未覆盖或无法在本环境验证的部分

- 真实上游协议回归：本机没有可用账号凭据，无法对所有 provider 做在线回放。生产容器日志显示 workbuddy / trae / codearts 三条链路在运行，但本轮未对其做协议级断言。
- `go test -race ./...` 已在 Windows/amd64 本机完整执行并通过（2026-12-29）。
- 前端视觉验收：已在生产真实数据下完成 9 个主页面 × 深浅色 × 1280/768/420 共 54 组，以及登录、错误态和两个弹窗；未使用真实移动设备，420px 为 Chromium viewport 模拟。详见 §6。
- 真实账号行为：按要求不在本机使用任何真实供应商账号；线上行为只通过云服务器部署后的日志与指标观察。
- 未验证“生产环境是否真的出现过由 2.1 导致的 502”：审计时的生产快照里 1,440 条 `incomplete` 中有 1,435 条 `upstream_terminal` / `downstream_terminal` / `flush_state` 全为空，无法据此判断是旧版本写入的行还是本轮修复能覆盖的真实缺陷。2.1 的结论来自代码路径与新增回归测试，不来自生产错误码统计。
- 生产 `incomplete` 按天集中在 12-16（464）、12-11（152）、12-15（140），与 12-17 之后的版本无关；这提示它更像某个历史版本的上游中断模式，但本轮没有上游抓包证据，故不作为结论。

## 6. 前端视觉验收记录（生产真实数据）

环境：生产 `http://127.0.0.1:3010` 容器、25 个账号、真实请求/usage/日志数据；Chromium headless，`artifacts/r17/` 保存截图（本地忽略，不提交）。

| 页面 | 覆盖 | 结论 |
|---|---|---|
| 概览 | `/`，深浅色，1280/768/420 | 真实指标、图表、账号池与流量分段正常，无溢出 |
| 用量 | `/usage`，深浅色，1280/768/420 | 模型/账号/供应商表、积分分布正常，无溢出 |
| 账号 | `/accounts`，深浅色，1280/768/420 | 25 个账号卡片、quota、签到、工具栏正常；修复后台 quota 502 噪声 |
| 模型 | `/providers`，深浅色，1280/768/420 | 分组表、模型状态与设置入口正常，无溢出 |
| 调度组 | `/model-pool`，深浅色，1280/768/420 | 组列表、策略提示与新增入口正常 |
| 接入与调试 | `/access`，深浅色，1280/768/420 | 对话与原始 API 区域正常 |
| 日志 | `/logs`，深浅色，1280/768/420 | 筛选、请求表、运行日志正常；420 使用内部横向滚动 |
| API 密钥 | `/keys`，深浅色，1280/768/420 | 密钥卡、创建入口和开关正常 |
| 系统设置 | `/system`，深浅色，1280/768/420 | 标签页、表单与开关正常；修复代理 placeholder 截断 |
| 登录/错误态 | `/login`，浅色 1280、深色 420、无效密钥 | 表单、错误提示和主题切换正常 |
| 添加账号弹窗 | 浅色 1280、深色 420 | 登录源列表、搜索、关闭/取消正常 |
| 供应商设置弹窗 | 浅色 1280 | 保底、代理、签到、模型限制、保存/取消正常 |

自动检查结果：54 个主页面组合均无 document 级横向溢出、空白页或导航异常；唯一控制台错误是上述后台 quota 502，已修复。登录错误态产生的 401 是预期行为。

### 3.3 生产宿主机安全更新待维护窗口（高，环境事实）

生产 ECS 当前为 Alibaba Cloud Linux 4，dnf updateinfo 显示 132 条可用安全更新，其中内核有 1 条 Critical；容器自身已运行最新应用镜像且健康，但宿主机内核/基础包更新需要维护窗口、数据库备份和重启验证。本轮先完成应用代码与容器内工具链修复，宿主机更新不在无确认的请求路径中自动执行。

## 7. PLAN 根因治理验收（模拟证据 / 线上证据 / 未覆盖）

本节对应 `C:\Users\guyu\Downloads\PLAN.md` 的七类根因治理，明确区分模拟证据、线上证据与仍无证据部分；不把单元测试绿灯等同于生产全量验收。

### 7.1 已模拟验证（本地/CI 模拟证据）

- 入口准入：`internal/core/admission` 覆盖全局、API Key、Provider 和渐进式内存预算；`internal/gateway` 覆盖认证后、读取 body 前获取许可，慢速/chunked/gzip bomb/超大 body、并发释放和 SSE 生命周期不占用总超时；`http.Server.ReadTimeout` 默认 90 秒（`CLI2API_BODY_READ_TIMEOUT`）。
- 凭据安全：外部只读主密钥文件/Docker Secret、AES-256-GCM v2 envelope、AAD 绑定类别/账号/格式/密钥版本、当前与上一版本 key ring、迁移前 SQLite backup + `quick_check` + SHA-256、失败回滚和旧字段擦除；生产入口使用 `app.Open`/`OpenStoreWithSecrets`。
- 账号状态：按账号串行化的 `AccountStateMachine`，状态版本、observed_at、source、epoch、不可变 `AccountSnapshot`、SQLite 恢复事实、legacy Qoder worker 与 in-process quota gate/cooldown parity 的模拟测试。
- 请求生命周期：Start/Finish 队列压力下不丢失、终态单向且幂等、stale-open 周期收敛、detail expiry 不清空 `finished_at`、有界关闭 flush 与 `telemetry_flush_timeout` 计数/日志。
- 路由可靠性：`AttemptPlan`、`AttemptOutcome`、`ReliabilityDecision`、默认 exhaustive 重试预算（每类失败均允许尝试全部合格候选，最大 256 上限）、客户端错误/模型不存在/TLS 校验/取消/参数错误不跨账号重试、SSE 响应头提交后禁止 failover、失败记录实际 `(account, model, member)`。
- Provider/协议：OpenAI `/v1/embeddings` 能力声明路由、Gemini `generateContent`/`streamGenerateContent` 独立 IR、音频/视频 capability matrix 与 fail-closed 标准错误、Responses `previous_response_id`/conversation 状态按 API Key/session/response 隔离并加密、Anthropic ↔ Responses 单跳转换和字段级 capability error。
- updater：宿主持久化 Job 为唯一事实源、revision/fencing token/artifact digest/backup path+hash/service instance ID、显式 transition table、下载 checksum/固定 digest/断点恢复、prepare/recreate/health/rollback 全程流量阻断、镜像+SQLite+updater binary 回滚、受认证 operator recovery、兼容性 floor、Linux/macOS/Windows 故障矩阵和 preflight 模拟测试。
- 工程门禁：Go race、关键 fuzz、provider capability matrix 与 adapter 注册一致性、request ledger/stale-open 指标、updater fault-injection matrix、前端 DOM/ARIA/低宽度与渲染 smoke 测试、Playwright Chromium 浏览器门禁与定时 fuzz targets。

### 7.2 线上/真实验证（已有证据）

- 生产 Linux 固定版本刷新、备份与 updater 状态收敛已有运维记录（见本报告 §2.44、§2.63、§2.77）。
- 生产前端 9 个主页面 × 深浅色 × 1280/768/420 视觉验收已有 Chromium 记录（见 §6）。
- 生产容器日志已覆盖 WorkBuddy/Trae/CodeArts 的流量观察，但不足以替代所有 provider 的协议级在线断言。
- 2026-12-31 在本机 WSL2 Ubuntu 26.04、Docker 29.1.3 和 Compose v2.40.3 上使用独立测试卷运行实际更新回滚。候选容器改写了 SQLite 并返回 readiness 503。更新器重新创建旧版本容器，恢复原镜像、数据卷和附加网络别名。`docker cp` 取出的 SQLite 通过 `quick_check` 和备份 SHA-256 一致性校验。宿主更新器二进制的 SHA-256 与演练前一致。
- 2026-12-31 对 `c23d2e23cf075231a587aa6695bd7e6eef921c34` 完成标准安全扫描。公共网关、控制台、legacy worker 管理面、provider egress/SSRF、SQLite 凭据、SSE、updater 和前端供应链面均无可报告发现。扫描报告保留在 Codex Security artifact 中，验证范围是仓库源码和测试，不替代生产宿主机证据。

### 7.3 仍无证据或需真实环境补充

- 待在生产 Linux 部署模板和维护窗口验证完整 apply → recreate → readiness 失败 → rollback 流程，以及宿主 updater 已被替换时的恢复。独立 Docker 演练覆盖了 readiness 失败时已经改写数据库的情况。
- macOS LaunchAgent、Windows Scheduled Task 的真实宿主端到端验收尚未执行；仅完成 asset matrix、脚本解析和模拟 runner 测试。
- 待使用生产网络和挂载配置复核 `docker cp`、网络别名和数据卷身份。
- 所有当前启用账号的 Provider 尚未逐一完成真实请求的已声明协议入口矩阵；每个 Provider 仍需按 PLAN 的已模拟/已真实验证/部分验证/无证据四态分别记录，并遵守最低价模型与 0.10 美元等值预算。
- 生产 3010 公网暴露、SSH root 密码登录、宿主机安全补丁更新属于运维状态，需在维护窗口完成实际端口/SSH/补丁 preflight 证据；代码 preflight 已实现但不能替代宿主机执行。

### 7.4 证据边界与状态校正

- 模拟证据仅代表本地/CI 测试、静态契约和故障注入；不把单元测试绿灯写为生产全量验收。
- 凭据安全以外部只读主密钥文件 / Docker Secret 为启动前提：`CLI2API_MASTER_KEY_FILE`、`CLI2API_MASTER_KEY_ID` 与可选 `CLI2API_MASTER_KEY_ROTATION_FILES` 缺失或无效时 fail-closed，密钥字节不写入仓库或日志。官方启动脚本在首次运行时创建 32 字节宿主密钥，并把路径写入 `deploy/.env`；直接 Compose 运行需要操作者自行提供该密钥。
- 宿主机安全补丁 preflight 不再仅凭包管理器索引 mtime 宣称已打补丁；待重启/未知应用状态报告 `unverified/unsafe` 或 fail-closed，真实补丁状态、公网暴露、SSH root 密码登录与回滚验收仍需外部宿主机证据。
- 后续路由可靠性默认预算为 exhaustive（每类失败可遍历全部合格候选，受 256 上限与总超时约束），不是“默认 0 次重试”。
