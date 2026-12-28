---
id: cli2api-refactoring-plan
title: Refactoring plan (audit follow-up)
scope: [backend, protocol, routing, storage, security, frontend]
status: current
read-when: 继续处理本轮审计遗留项、或决定下一批改动顺序时
summary: 按证据与性价比排序的改造清单；每项给出根因、方案、涉及模块、收益、风险、验证与完成标准。
related: [docs/audit-report.md, docs/ARCHITECTURE_TARGET.md, docs/REFACTORING.md]
last-updated: 2026-12-28
---

# 改造计划（审计后续）

排序原则：先修“会返回错误结果”的，再修“每请求都要付”的，最后才是结构性的。
每项都标注状态。`AGENTS.md` 的 `docs/REFACTORING.md` 记录的是已完成的历史包拆分（S00–S15），本文不复述，也不建议重跑。

## 状态总览

| # | 项目 | 类型 | 状态 |
|---|---|---|---|
| R1 | usage 帧清空 finish_reason | 正确性 | 已完成 |
| R2 | 流式转发每分片两次 JSON 解析 | 性能 | 已完成 |
| R3 | 会话标识强制整包解码 | 性能 | 已完成 |
| R4 | 工具名无条件重新编码 | 性能 | 已完成 |
| R5 | thinking 清理器无条件整包走查 | 性能 | 已完成 |
| R6 | 每请求两条 reasoning 日志 | 成本/噪声 | 已完成 |
| R7 | `/v1` 方法语义与 404 形状 | HTTP 正确性 | 已完成 |
| R8 | 保留期清理与请求日志共用丢队列 | 运维可靠性 | 已完成 |
| R9 | stderr 未脱敏 | 安全 | 已完成 |
| R10 | 账号级配额冷却后快照永久过期 | 可靠性 | 已完成 |
| R11 | 协议层“一次解析、多次消费” | 结构 + 性能 | 已完成 |
| R12 | 安全策略单一入口 | 结构 | 已完成 |
| R13 | 管理面版本化 | 结构 | 已完成 |
| R14 | 配额窗口重置预测 | 调度 | 已完成 |
| R15 | 网关自身耗时分段 | 可观测 | 已完成 |
| R16 | 转换流不再缓存整段回复 | 内存 | 已完成 |
| R17 | 前端逐页视觉验收 | 前端 | 已完成 |
| R18 | 全新安装拿不到控制台密钥 | 可用性 | 已完成 |
| R19 | SQLite 读写连接分离 | 可靠性 | 已完成 |
| R20 | 请求日志明细上限保留汇总 | 可靠性 | 已完成 |
| R21 | 聚合密钥模型列表以调度组为准 | 正确性 | 已完成 |
| R22 | aggregation-only grant 逻辑路由一致 | 正确性 | 已完成 |
| R23 | WorkBuddy 11102 跨供应商 failover | 正确性 | 已完成 |
| R24 | 控制台密钥暴力尝试限流 | 安全 | 已完成 |
| R25 | 自定义中转 GROUP_CLOSED 目录错误 | 可观测/路由 | 已完成 |
| R26 | 无凭证认证 fail-closed | 安全 | 已完成 |
| R27 | 目录刷新退避与启动去重 | 可靠性 | 已完成 |
| R28 | 自适应调度利用临期积分 | 调度 | 已完成 |
| R29 | 聚合成员身份与同账号多成员故障切换 | 路由正确性 | 本地完成 |
| R30 | 免费模型额度豁免与保守零价解析 | 路由正确性 | 本地完成 |
| R31 | 签到真实状态与积分缓存刷新 | 签到正确性 | 本地完成 |
| R32 | 目录刷新合并与固定版本更新安全 | 可靠性与更新 | 本地完成 |
| R33 | 固定版本发布标记与回滚能力协商 | 发布/更新 | 本地完成 |
| R34 | 控制台目录老化与非阻塞读取 | 目录新鲜度 | 本地完成 |
| R35 | 空闲期低成本自检 | 可用性/资源成本 | 本地完成 |
| R36 | 固定版本生产刷新与 updater 回滚验收 | 发布/运维 | 部署完成 |
| R37 | 受限账号 `auto` 白名单和原生映射 | 路由正确性 | 本地完成 |
| R38 | 免费模型 quota cooldown 的 executor 路径 | 路由正确性 | 本地完成 |
| R39 | force-ready 与 Qoder 附加额度真值 | 配额正确性 | 本地完成 |
| R40 | 额度包失效与未知单位的恢复判据 | 路由正确性 | 本地完成 |
| R41 | 签到状态同步不得伪造 claim 时间 | 签到正确性 | 本地完成 |
| R42 | 明确 `model_not_found` 的成员 failover | 路由正确性 | 本地完成 |
| R43 | 受限 `auto` 的模型级冷却候选选择 | 路由正确性 | 本地完成 |
| R44 | 免费成员的受限 `auto` 额度豁免 | 路由正确性 | 本地完成 |
| R45 | upstream already 签到结果的调度闭环 | 签到正确性 | 本地完成 |
| R46 | 同账号 Probe gate 与 lifecycle generation fence | 运行时正确性 | 本地完成 |
| R47 | sticky 逃逸地域范围与 Acquire attempt 记账 | 路由正确性 | 本地完成 |
| R48 | 完整 SSE frame 与多行 data 语义 | 协议正确性 | 本地完成 |
| R49 | 健康额度定期复验与签到写入排序 | 配额/签到正确性 | 本地完成 |
| R50 | 冷目录非阻塞读取与版本竞态围栏 | 目录正确性 | 本地完成 |
| R51 | quota Windows 与 package 明细优先级 | 配额语义 | 本地完成 |
| R52 | 聚合目录跟随当前文档成员 | 目录正确性 | 本地完成 |
| R53 | 固定版本刷新同步 release target SHA | 发布正确性 | 部署完成 |
| R54 | 无刷新时间的旧目录由控制台触发填充 | 目录新鲜度 | 本地完成 |
| R55 | 真实 TLS 证书错误不跨账号重试 | 路由正确性 | 本地完成 |
| R56 | 非流式在途尝试受路由总时限约束 | 路由可靠性 | 已完成 |
| R57 | 额度探测不清除探测期间新写入的冷却 | 配额正确性 | 已完成 |
| R58 | Native Responses 保留聚合 fallback 预算 | 路由正确性 | 已完成 |
| R59 | aggregation-only key 接受 slash logical ID | 兼容性 | 已完成 |
| R60 | 目录保留明确声明的 `auto` 模型 | 目录正确性 | 已完成 |
| R61 | SSE message heartbeat 不按错误处理 | 协议正确性 | 已完成 |
| R62 | 旧签到 URL 可进入控制台重定向 | 兼容性 | 已完成 |
| R63 | updater 以 readiness 验证更新结果 | 更新可靠性 | 已完成 |
| R64 | 受限 `auto` 额度阻塞时选择确认免费的成员 | 路由正确性 | 已完成 |
| R65 | WorkBuddy 6004 使用供应商重置窗口 | 路由可靠性 | 已完成 |
| R66 | 晚到流失败记录实际尝试模型 | 路由正确性 | 已完成 |
| R67 | updater 状态持久化与重启恢复 | 更新可靠性 | 已完成 |
| R68 | 账号卡片区分账号级与模型级错误 | 前端语义 | 已完成 |
| R69 | updater readiness 检查与重启维护状态避免互锁 | 更新可靠性 | 已完成 |
| R70 | 固定版本 refresh 累计发布说明 | 发布正确性 | 已完成 |
| R71 | 请求指标口径统一、路由契约测试与网关基线 | 可观测/契约 | 已完成 |
| R72 | 非流式 Responses 单次生成、bridge 降级与路由总时限 | 协议正确性 | 已完成 |
| R73 | OpenAI Chat 流完成状态与诊断 | 协议正确性 | 已完成 |
| R74 | Responses 流事件与终止诊断 | 可观测 | 本地完成 |

---

## R1 usage 帧清空 finish_reason（已完成）

- **问题**：`gateway/openai_stream.go` 合并 usage 后无条件写 `stats.FinishReason = usage.FinishReason`；`ParseUsagePayloadWithSource` 从不填该字段。
- **根因**：`RelayStats.MergeUsage` 已有“空值不覆盖”的保护，但合并之后又直接赋值绕过了它。
- **方案**：仅在 `usage.FinishReason != ""` 时覆盖。
- **验证**：`TestRelayOpenAIStreamKeepsFinishReasonWhenUsageSharesTheChunk`（断言不出 502、出现 `[DONE]`、usage 仍合并）。
- **完成标准**：该测试通过，且既有 salvage 测试不变。

## R2 流式转发每分片两次 JSON 解析（已完成）

- **问题**：`for _, line := range lines` 循环对每一行跑 `SSEDeltaFinishReason` + `parseStreamUsageLineWithSource`，内容分片两者都不需要。
- **方案**：`stream.StringMayCarryFinishReason` / `StringMayCarryUsage` 零分配字节扫描门控。
- **收益**：`BenchmarkRelayOpenAIStream` 0.77 ms / 4484 allocs → 0.20 ms / 453 allocs（先字节门控到 0.26 ms / 1059，再对帧切片原地压缩并复用输出缓冲）。
- **风险**：字节门控可能漏判 → 只在“带引号的成员名”上匹配，JSON 中转义后不会误判为缺失；假阳性只多解析一次。
- **验证**：既有全部流式测试 + 新增基准。

## R3 会话标识强制整包解码（已完成）

- **问题**：`conversationIDFromRequest` 对每个请求 `json.Unmarshal(body, &map[string]json.RawMessage)`。
- **方案**：无 `"metadata"` 且无会话别名字节时不解析；会话头优先。
- **收益**：128 KB body + 会话头 311 µs → 12 µs，分配 29 → 2。
- **风险**：别名集合必须覆盖 `conversationBodyKeys` 全部键；已用“带前导引号的前缀”匹配（`"session` / `"conversation` / `"prompt_cache_key` / `"promptCacheKey` / `"thread` / `"task` / `"chat`）。
- **验证**：`session_context_test.go` 全绿；新增两个基准。

## R4 工具名无条件重新编码（已完成）

- **问题**：`SanitizeChatToolNames` 无论是否改写都逐项解码 + 整体 `json.Marshal`。
- **方案**：`rewriteToolObjectTracked` 返回是否改动；数组仅在改动时重新编码。比较用 `mustJSONString(safe)` 与原 raw 字节，保留“名称带空白会被规范化”的旧行为。
- **收益**：40 个合规工具从“解码 + 编码”降到“仅解码”（360 µs / 1822 allocs）。
- **风险**：命名冲突（两个原名称映射到同一安全名）仍必须触发改写 —— 由 `uniqueToolName` 的 `used` 表保证，`safe != raw` 时才算改动。
- **验证**：`tools_test.go` 全绿；新增 `BenchmarkSanitizeChatToolNames*`。

## R5 thinking 清理器无条件整包走查（已完成）

- **问题**：默认开启，对每条消息/每个 block 逐个 `Unmarshal`。
- **方案**：入口字节门控（`thinking"` / `"signature"`）。
- **语义变化**：无效 JSON 现在由后续 `ParseMessages` 报 400，而不是由清理器报错。已确认没有测试依赖旧错误文本。
- **验证**：`thinking_rectifier_test.go` 全绿。

## R6 每请求两条 reasoning 日志（已完成）

- **方案**：`executor.reasoningDebugOn()`（`CLI2API_REASONING_DEBUG`）门控 `Prepare` 与 `logResolvedReasoning`。
- **风险**：排障时看不到这两行 → 文档需说明开关；两个值仍写入 `request_logs.requested_reasoning/resolved_reasoning`。
- **验证**：`executor` 测试全绿（无测试依赖这两行输出）。

## R7 `/v1` 方法语义与 404 形状（已完成）

- **方案**：`/v1/models` 仅 GET/HEAD；三个 POST 入口 405 加 `Allow`；`/v1/` 兜底返回 JSON 错误结构；`X-CLI2API-Rectified` 加入 `Access-Control-Expose-Headers`。
- **风险**：客户端若用非 GET 探测 `/v1/models` 会开始收到 405（这正是目的）。
- **验证**：`server` / `gateway` 测试全绿。

## R8 保留期清理与请求日志共用丢队列（已完成）

- **问题**：`purgeOnce` 投递到容量 256 的丢队列，忙时静默停止清理。
- **方案**：在自己的 goroutine 上直接执行。
- **风险**：清理期间会占用唯一的 SQLite 连接约几十毫秒到数秒 → 请求日志写入可能排队；比“永不清理”更好。
- **验证**：`logs` 测试全绿；生产观察 `docker logs` 中的 `expired detail of ...` 定期出现。

## R9 stderr 未脱敏（已完成）

- **方案**：`logs.RedactingWriter` 包在 `MultiWriter(os.Stderr, ring)` 外层；`log` 与子进程 `MaxLogWriters` 两条链路都覆盖。
- **风险**：正则替换作用于每行，`sk-live-...` 之类会被替换成 `sk-[redacted]`；调试时看到的是脱敏后的值（这是目的）。
- **验证**：`logs` / `app` / `api` 测试全绿。

## R10 账号级配额冷却后快照永久过期（已完成）

- **方案**：`quotaNeedsRevalidation` 对所有 provider 的账号级 quota 冷却返回 true（只读探测，受既有 per-account 探测阶梯限流）。
- **解除**：`clearRecoveredQuotaCooldown` 在探测结果**证明仍有容量**时解除账号级冷却。判据 `quotaInfoShowsCapacity`：有 windows/packages 时要求每个桶都还有余量；只有数字时要求 `Remaining > 0`；仅凭 `Percentage` 不解锁；provider 完全不报配额时永不解锁。
- **风险**：解除过早会退化成 429 循环 —— 由「每个桶都要有余量」和「必须报数字」两条约束挡住。
- **验证**：`TestQuotaNeedsRevalidationCoversAccountQuotaCooldown`、`TestQuotaInfoShowsCapacity`（13 个分支，含 windows 全空/部分耗尽、packages 为空、仅 percentage、Available 标志无余量）。

---

## R11 协议层“一次解析、多次消费”（已完成）

- **原问题**：会话标识、rectify、IR、compat 与工具名各自消费原始 body，长历史请求对同一顶层对象反复解码。
- **最终实现**：
  - `ResponseToolNames(NativeRequest.Body())` 改为复用校验阶段解出的 `tools` 成员（审计 §2.12）；120 轮 Codex 形态请求体 215 µs → 13.9 µs、48 KB → 6.8 KB。
  - `/v1/responses` 的 IR 覆盖与 `Compat()` 直接复用 `ParseNativeResponses` 的顶层成员；input 数组改为结构化对象检查，不再为每个 turn 分配 `RawMessage`。20 turn 基准 190 µs / 133 allocs → 59 µs / 55 allocs。
  - `/v1/messages` 删除与 wire struct 完全相同的 IR overlay；`ParseMessagesEnvelope` 一次同时得到 wire 请求和会话别名，rectifier 直接复用已解析 model，只有真正改写 body 时才重新解析。共享请求读取器也不再复制并校验所有合法 body。
  - `NativeRequest.Body()` 继续逐字节保留客户端原文，provider identity prepare 的透传语义不变。
- **实测**：Messages 解析约 52–77 µs / 99 allocs → 26 µs / 63 allocs；新增的 2 次分配来自会话 hints，但消除了独立的 model decode 和可能的整包 session map decode。300 KB body 读取约 290 µs → 18 µs。
- **验证**：Responses/Messages 协议矩阵、identity 契约、`TestParseMessagesEnvelopeCarriesWireAndSession`、`TestConversationIDFromMessagesMatchesLegacyParser` 与相关 benchmark 全绿。
- **完成标准**：热路径不再为会话、rectifier、IR overlay 或工具名重复整包解析；`/v1/responses` 分配数下降 ≥50%。

## R12 安全策略单一入口（已完成）

- **问题**：SSRF 地址分类在 8 个 provider override host、custom usage/base、CodeArts image fetch、cloud dial guard 重复实现；body 上限、CORS 和 UI 安全头也散落在 config/gateway/server。
- **方案**：在 `internal/core/policy` 建立共享策略：`IsPublicIP` / `IsLANBlockedIP` / `ValidatePublicHost` / `ValidateLANHost`，以及 gateway body cap、CORS、UI security headers（含 CSP）和 usage/image private-host 环境变量名。
- **SSRF**：所有 provider override host 改为 `ValidatePublicHost`；custom base 改为 `ValidateLANHost`；custom usage、CodeArts image fetch、cloud dial 共用同一 public-IP 表。RFC1918、loopback、CGNAT、link-local、metadata、documentation/benchmark、multicast 和 unspecified 的既有边界保持不变。
- **HTTP**：`config.DefaultMaxRequestBodyBytes`、gateway 的 64 MiB 默认上限、CORS origin/methods/headers/max-age 和 UI `X-Content-Type-Options` / `X-Frame-Options` / `Referrer-Policy` / CSP 均从同一策略读取。
- **验证**：`TestPublicIPPolicyTable`、`TestHostPolicyTable`、`TestHostPolicyErrorsNameSubject`、`TestSharedHTTPPolicyValues`，以及全部 provider/custom/codearts/cloud/server 既有测试通过。
- **完成标准**：新增 provider 只需要调用共享 host guard，不再复制地址分类；网关和 UI 的安全默认值只有一个来源。

## R13 管理面版本化（已完成）

- **方案**：新增 `/api/v1/*` 显式前缀和 `X-CLI2API-API-Version: 1`；server 将版本前缀内部重写到既有 `/api/*` 路由，旧前缀继续接受一个兼容窗口。
- **前端**：`apiFetch` 统一加版本头，`versionedApiPath` 统一给旧 `/api/*` 调用加 `/api/v1` 前缀；事件流和 `/api/chat` 流式请求也走同一入口。
- **错误契约**：未知路径版本或请求头版本返回 400 `unsupported_api_version`；响应始终告诉客户端当前支持版本。
- **验证**：`TestResolveConsoleAPIRequest`、`TestVersionedConsoleRouteAndResponseHeader`，以及前端 `apiVersion.test.ts` 和 build/lint。
- **完成标准**：前端可以在不改旧服务端路由的前提下迁移到 v1；后续 v2 可以通过同一版本入口保留 v1 窗口。

## R14 配额窗口重置预测（已完成）

- **约束**：只在 provider 真实上报 `QuotaWindow.ResetAt` 时参与排序；缺失、过期或无法解析的值不参与。
- **实现**：FEFO 候选增加 quota remaining/reset 字段；在同一 provider family 内，只有所有候选的剩余量都已知且相等、并且每个候选都有未来 reset 时间时，才进一步保留最早 reset 的候选。否则完全沿用原有 expiry-day + round-robin。
- **生产核对**：当前 25 个生产账号没有 `reset_at` 信号（Devin 窗口字段存在但当前无 Devin 账号），因此实时选择行为不变；合成测试覆盖有信号、缺信号和剩余量不同三种路径。
- **验证**：`TestSelectFEFOEqualRemainingUsesSoonestReset`、`TestSelectFEFOMissingResetPreservesRoundRobin`、`TestSelectFEFODifferentRemainingIgnoresReset`、`TestFEFOResetCandidateIdxUsesSoonestResetOnlyForEqualKnownRemaining`、`TestCandidateCarriesFEFORemainingAndReset`。
- **完成标准**：FEFO 在“剩余量相同”时能按重置时间打破平局，且无信号时不改变行为。

## R15 网关自身耗时分段（已完成）

- **问题**：请求日志只有总延迟和 TTFB，无法区分入站解析、路由准备与首个上游尝试的耗时。
- **方案**：新增 migration `044_request_log_gateway_timing.sql` 追加可空列 `parse_ms` / `upstream_start_ms`；request-local `reqtiming.Sample` 记录请求接收、解析完成，recorder 在首个 provider attempt 上写入 `upstream_start_ms`，failover 不移动边界。
- **兼容**：两个新列均可空，旧记录保持 NULL；`request_logs` 的异步写入队列和既有统计口径不变。
- **可观测性**：`/api/logs/stats` 增加 `gateway.parse_{avg,p50,p95}_ms` 与 `gateway.upstream_start_{avg,p50,p95}_ms`，概览流量卡和日志详情显示分段值。
- **验证**：`TestChatRequestLogsGatewayTiming`、`TestRecorderPublishesFirstUpstreamStart`、`TestRequestLogGatewayTimingRoundTripAndStats`、`TestSampleTracksFirstMilestones`、`TestSampleRejectsBackwardsMilestones`。
- **完成标准**：控制台能显示网关自身耗时分布，且 `request_logs` 写入仍异步。

## R16 转换流不再缓存整段回复（已完成）

- **问题**：`streamedChatOutput` 无条件累积全部 content/reasoning，而 Anthropic 转换器逐条下发增量、从不读它们。
- **方案**：`consumeOpenAIStream` 增加 `collectText` 参数（Anthropic 传 false，Responses 传 true）；首 Token 判定改用始终累加的 `textBytes`，判定语义不变。
- **实测**（400×512 B，约 205 KB 文本）：4.37–4.51 ms / 3.59 MB → 3.58–3.93 ms / 2.68 MB。
- **验证**：`BenchmarkAnthropicStreamConversionLongText`；gateway 全部流式测试不变通过。

## R19 SQLite 读写连接分离（已完成）

- **问题**：`store.SetMaxOpenConns(1)`，控制台聚合查询与请求日志异步写共用一条连接。审计快照上 `SummarizeModelCosts` 全量扫描 49k 行 92 ms，730 天窗口约 70 万行时约 1.3 s，足以把 256 容量的写队列拖到丢行。
- **方案**：WAL 下保持 1 个写连接，另开 4 个 `query_only=1` 连接；请求日志列表、stats/usage/cost 聚合和请求详情查询全部走池，写入与事务仍走单写池。
- **实现**：`Store.readDB` 使用独立 DSN，每连接保留 `busy_timeout`、page cache 和 `query_only`；`Close`/`ReplaceDB` 正确收拢两个池。没有把写连接改成多写池，因此原有事务串行语义不变。
- **验证**：`TestStoreSeparatesWriterAndQueryOnlyReaders` 验证 1 写 / 4 只读连接及拒绝 schema 写入；`TestReadPoolServesRequestLogViewsDuringWriterTransaction` 在写事务持锁期间并发完成日志列表与成本聚合；`go test -race ./internal/store` 通过。
- **完成标准**：请求日志聚合不再占用异步写连接，读池能跨写事务返回一致快照，异常/关闭路径无泄漏。

## R20 请求日志明细上限保留汇总（已完成）

- **问题**：`PurgeRequestLogs` 超过明细行上限时整行删除最老记录，连同 usage、token、cost 等长期汇总列一起丢失。
- **方案**：抽出事务内共用的 `expireRequestLogDetailWhere`；时间窗口和行数上限都只清子表与详情列，保留 `request_logs` 汇总和 `detail_expired=1`。只有超过 totals 保留期的行才整行删除。
- **验证**：`TestRequestLogsCapExpiresOldestDetailAndKeepsTotals` 验证五行全部保留、最老两行转汇总、三张子表明细清空；`go test ./internal/store ./internal/logs` 通过。
- **完成标准**：行数上限限制明细体积而不缩短长期统计窗口，汇总查询结果不因 cap 变化。

## R21 聚合密钥模型列表以调度组为准（已完成）

- **问题**：聚合密钥的 `/v1/models` 先依赖实时供应商目录，目录为空、冷启动或成员缺失时会少返回已配置调度组；响应也没有禁止身份相关缓存。
- **方案**：`control.AggregationKeyModels` 直接枚举已启用调度组，目录只补充能力字段；真实 provider grant 仍过滤不可路由成员。gateway 增加 `Cache-Control: no-store` 与 `Vary: Authorization, X-Api-Key`。
- **验证**：control 覆盖空/部分目录、provider grant、aggregation-only sentinel；app 覆盖真实接线；gateway 覆盖缓存隔离头。
- **完成标准**：密钥返回集合与已启用调度组一致，供应商目录变化不会改变集合，切换聚合开关后客户端不会复用旧列表。

## R22 aggregation-only grant 逻辑路由一致（已完成）

- **问题**：`aggregation` sentinel 可以在模型列表中展开全部调度组，但 Resolve 会过滤掉所有真实 provider 成员，导致可见不可调用。
- **方案**：Resolve 对 aggregation-only grant 放行逻辑组成员，真实 provider 直连仍由 ProviderAllowed 保持拒绝；混合 grant 继续按真实 provider/region 过滤。
- **验证**：control 新增 aggregation-only Resolve 测试，accounts 既有真实 provider 拒绝测试继续通过。
- **完成标准**：模型列表可见性与逻辑请求的可解析性一致，且不扩大真实模型直连权限。

## R23 WorkBuddy 11102 跨供应商 failover（已完成）
- **问题**：WorkBuddy 对账号未接入模型返回 HTTP 400 + code 11102，provider 分类器按通用 400 标记 invalid_request，聚合请求不切换下一供应商。
- **方案**：provider 先按 envelope 语义码分类，再回退 HTTP 状态；11102 和模型缺失文案归为 model_not_available。executor 提取顶层 `msg`，对错误 hint 做二次提升，失败仅剔除该账号的模型并设置 15 分钟模型级负缓存，不冷却整个账号。attempt 明细持久化 error_code 与 route_model，045 迁移兼容已有列但无迁移记录的数据库。
- **验证**：provider/executor 分类测试与 WorkBuddy→custom 聚合流式 failover 回归测试。
- **完成标准**：11102 在当前请求内越过失效成员并落到下一供应商，坏模型从对应账号目录移除。

## R24 控制台密钥暴力尝试限流（已完成）

- **问题**：控制台 `/api/*` 使用单个静态密钥，生产入口直接监听公网，连续错误 key 没有应用层退避。
- **方案**：按直连客户端地址统计失败，1 分钟内 10 次失败后阻断 1 分钟，返回 `429` 和 `Retry-After`；成功认证清除计数，不把成功请求计入失败预算。
- **边界**：不信任客户端可伪造的 `X-Forwarded-For`；反向代理部署时需在可信代理层配置真实客户端地址。
- **验证**：`TestConsoleAuthLimiterBlocksAndRecovers`、`TestWithConsoleKeyRateLimitsInvalidSecrets`、`TestConsoleAuthClientKeyUsesRemotePeerOnly`。

## R17 前端逐页视觉验收（已完成）

- **覆盖**：生产真实数据下，概览、用量、账号、模型、调度组、接入与调试、日志、API 密钥、系统设置共 9 个主页面 × 深浅色 × 1280/768/420 三档宽度，共 54 组截图；另覆盖登录页、错误态、添加账号弹窗和供应商设置弹窗。
- **自动检查**：54 组均无 document 级横向溢出、空白页、导航失败或运行时异常；`npm run build`、`npm test`、`npm run lint` 通过。
- **修复 1**：账号页挂载时对缺失 quota 的账号改用非强制后台刷新，避免上游 quota 空响应把页面加载变成 502 控制台噪声；手动“更新状态”仍强制刷新。
- **修复 2**：系统设置统一代理出口使用独立短 placeholder，避免窄输入框截断。
- **留档**：生产截图保存在本地忽略目录 `artifacts/r17/`；总结见 `docs/audit-report.md` §6。
- **完成标准**：主要页面在深浅色 + 1280/768/420 三档宽度下均有截图留档，无控制台报错、无布局错乱。

---

## R18 全新安装拿不到控制台密钥（已完成）

- **问题**：启动只打印生成密钥的 8 位前缀，环境变量被刻意忽略，轮换接口又需要先认证。
- **方案**：`app.publishConsoleKey` 写入 `<dataDir>/admin-key.txt`（0600），轮换后刷新，日志只打印路径。
- **风险**：密钥落盘 → 与 SQLite 同一信任边界（SQLite 里本来就有同一个值）。
- **验证**：`internal/app/console_key_test.go`（写入、轮换刷新、幂等、缺参跳过；Windows 跳过权限断言）。
- **完成标准**：全新实例能按 `deploy/README.md` 的说明取到密钥并登录（本机空实例已实测）。

---

## R25 自定义中转 GROUP_CLOSED 目录错误（已完成）

- **问题**：`/v1/models` 返回 `GROUP_CLOSED` 错误信封时被当成 JSON 解码失败；通用 4xx 还会被归为 invalid_request，阻断跨供应商 failover。
- **方案**：保留错误 code/message，将分组未开放归类为可重试 unavailable，并在运行时日志中记录 provider 阶段而非 decode。
- **并发治理**：同一账号的目录刷新按 inflight attempt 合并，启动阶段多个触发源共享一次上游调用。
- **验证**：custom/runtime/executor 定向测试、全量 Go 测试、`go vet` 和 race 测试。
- **完成标准**：目录错误可被准确观测，逻辑模型请求会继续尝试其他供应商，而不是在错误解码上终止。

## R26 无凭证认证 fail-closed（已完成）

- **问题**：控制台密钥和命名密钥存储都为空的错误装配会返回 console 身份，使 `/api` 可能无认证开放。
- **方案**：认证器在没有任何 credential source 时直接拒绝请求。
- **验证**：`TestVerifierRejectsInvalidKeyAndFailsClosedWithoutConfiguration` 与 server/auth race 测试。
- **完成标准**：密钥初始化异常不会扩大管理面权限。

## R27 目录刷新退避与启动去重（已完成）

- **问题**：并发合并无法覆盖串行启动触发与周期全量刷新；失败账号仍被每轮全量回调重试，退避等级被虚增。
- **方案**：目录回调和 `refreshAccountModels` 增加自动/强制语义；所有启动触发共享 inflight/退避，自动刷新跳过 `catalogRetryAt` 内的账号；周期 refresher 等待首个 tick；人工/版本切换仍可强制刷新；provider 错误日志使用解析后的 message。
- **验证**：`TestCatalogBackgroundRefresherWaitsForInterval`、`TestRefreshAccountCatalogsBulkHonorsFailureBackoff`、`TestCatalogEscalationLogOnlyForAuth`、provider envelope 测试和全量 Go 测试。
- **完成标准**：同一账号在退避窗口内不会被周期刷新再次探测，日志计数与实际失败次数一致，人工刷新仍能立即恢复。

## R28 自适应调度利用临期积分（已完成）

- **问题**：低权重 WorkBuddy 账号仍有临期余额，但在低并发下可能长期得不到流量。
- **方案**：自适应评分增加有界的临期积分紧迫度；仅接受新鲜、正余额、可解析的包到期日，14 天窗口内线性加成，未知/陈旧数据不生效。
- **验证**：`TestAdaptiveQuotaBoostUsesFreshExpiringCredits`、`TestAdaptiveQuotaBoostIgnoresUnknownOrFreeCredits`、`TestAdaptiveScoreWithQuotaBoostIsAdditive` 与 core route/executor 测试。
- **完成标准**：临期积分账号在健康可用时获得合理流量，基础权重、故障 failover、配额过滤和无关账号权重保持原有语义。

## R29 聚合成员身份与同账号多成员故障切换（本地完成）

- **问题**：聚合成员归一化会误改组织级模型名，空 provider 会被默认成 Qoder；同一账号暴露多个成员时，旧重试预算按账号计数且失败后重解析成员，可能把失败记到另一个优先级并阻止剩余成员。
- **方案**：先保留原始 provider/region 解析模型前缀，再规范化 family/region；拒绝空 provider；按具体 `(account, member)` 对计算尝试预算，记录请求内已尝试成员，并在派发前快照实际成员、优先级和模型。
- **验证**：`internal/accounts` 身份归一化测试、`TestAggregateSameAccountTriesSecondMemberWithinBudget`、`TestAggregatePriorityFailureUsesAttemptedMemberTier`、`TestAggregateChatFailsOverAcrossMembersOnOneAccount`。
- **完成标准**：跨供应商/跨区域/同账号多成员均可按策略故障切换，失败优先级不漂移，空 provider 不再静默落到 Qoder。

## R30 免费模型额度豁免与保守零价解析（本地完成）

- **问题**：账号配额耗尽或处于账号级 quota 冷却时，已确认零价模型也会被一并过滤；反过来，负价格或显式正价字段可能被误判为免费。
- **方案**：以目录确认的 `FreeModels` 作为唯一免费豁免依据，仅 quota 冷却允许免费模型绕过，认证/网关/模型级冷却仍阻断；Qoder、QwenWork、Trae 只把权威零价字段解析为免费，缺失或未知不猜测。
- **验证**：`free_model_quota_test.go`、Qoder/QwenWork/Trae 目录测试，以及全量 executor 测试。
- **完成标准**：付费模型不泄漏到额度冷却账号，确认免费模型仍可请求，未知定价保持保守。

## R31 签到真实状态与积分缓存刷新（本地完成）

- **问题**：CodeArts 确认失败/404 可能被报成成功；WorkBuddy 缺少 `today_checked_in` 会被当成未签到；签到成功后旧余额缓存和无关冷却可能被错误清除。
- **方案**：CodeArts 保留旧版缺少 confirm 接口的兼容，但明确 benefit/campaign/credit not found 必须报错；WorkBuddy 缺失今日标志时状态返回 unknown，仍允许幂等 claim 但必须由上游明确 true 验证成功；成功签到只清认证冷却，并用 generation fence 防止签到前计费读取回写缓存。
- **验证**：CodeArts 404/500 确认测试、WorkBuddy 缺标志/缓存 fence/令牌轮换测试、runtime 冷却隔离测试。
- **完成标准**：没有上游确认不落假成功，真实额度/缓存刷新，模型级和额度冷却不被误清。

## R32 目录刷新合并与固定版本更新安全（本地完成）

- **问题**：目录刷新期间每个进入 Prepare 的请求都会启动等待同一 leader 的 goroutine；固定版本刷新缺少构建时间保护和回滚能力协商，旧更新器可能展示必失败的回滚入口。
- **方案**：在 Manager 层合并自动目录刷新扇出；固定版本发布写入 SHA/构建时间标记并拒绝用更旧构建覆盖新构建；回滚必须由宿主机更新器显式声明 `allow_downgrade`，控制台隐藏不支持的回滚操作。
- **验证**：`TestEnsureModelCatalogsCoalescesConcurrentAutomaticPasses`、update/updater 测试、前端测试与 build/sync。
- **完成标准**：目录刷新无请求级 goroutine 膨胀，固定版本更新可识别新构建且不会降级，回滚能力与 UI 一致。

## R33 固定版本发布元数据与归档隔离（本地完成）

- **问题**：发布构建标记 HTML 注释会被 changelog 归档解析带进 `CHANGELOG.md`；固定版本刷新资产在发布前缺少本地校验和复核。
- **方案**：`release-notes.py` 在归档解析时剥离 `cli2api-build-*` 标记；发布任务在上传/切换前校验 updater 资产 SHA256 manifest。
- **验证**：`python scripts/release-notes.py self-test`、`validate`、发布工作流静态检查。
- **完成标准**：归档正文不出现私有构建注释，发布资产在切换前完成完整性校验。
## R34 控制台目录老化与非阻塞读取（本地完成）

- **问题**：池级读取只后台补齐“缺失”目录，超过 TTL 的已存在目录在无网关流量时不刷新；单账号读取遇到缺失目录同步等待慢 `/models`，弹窗卡住。
- **方案**：控制台读取统一识别缺失与老化快照；池级和已有快照的单账号读取后台合并补齐并立即返回当前投影；当时单账号首次无快照仍同步刷新以返回明确错误。R50 后首次缺失 L0 也后台填充，并用 `catalog_refreshing` / `CatalogStatus` 反馈，不阻塞账号弹窗。
- **验证**：`internal/control` 新增老化/首次失败/非阻塞用例，前端 build/sync 与账号弹窗逻辑通过 lint/build。
- **完成标准**：慢供应商不阻塞控制台；无网关流量时老化目录仍会被后台刷新；首次失败可见且不再伪装为空列表。

## R35 空闲期低成本自检（本地完成）

- **问题**：长时间无真实请求时，路由、协议和账号可用性问题只能等用户触发；手工模型探测会扫全部账号并消耗额度。
- **方案**：新增默认开启的空闲自检，30 分钟无推理流量后每小时至多一次、每天至多 24 次；单 token、关闭推理、非流式；优先确认免费模型，付费回退需显式开启；有真实请求在途跳过；探测不写冷却、不写请求日志、不移动轮询游标。
- **验证**：配置解析、候选排序、空闲门槛、每日预算、在途跳过、单次探测不改冷却等单测；`go test ./...` 与关键包 `-race` 通过。
- **完成标准**：空闲期能低成本覆盖真实请求链路，同时不会明显消耗积分或干扰调度。

## R36 固定版本生产刷新与 updater 可回滚验收（升级部署完成，回滚待验收）

- **问题**：生产升级时镜像 digest 刷新和大资产下载会超过 15 分钟 prepare 窗口；旧 `docker inspect` 只确认镜像 ID，难以确认同标签刷新是否成功。
- **方案**：每次升级前生成带 SHA-256 与 `PRAGMA integrity_check` 的 SQLite 备份；按 Release checksum manifest 校验宿主 updater；镜像拉取后执行 updater Apply，并保留健康检查失败自动回滚、`same_version_refresh` 和 `allow_downgrade`。
- **验证**：2026-12-23 通过 Codex 内置浏览器读取生产 `/health` 与 `/ready`，均报告 `v0.8.20`、commit `84be412b245834de9df1adf2af1e3ac9b1612354`，ready 为 true。之前记录的成功升级和备份校验仍有效。
- **状态**：Linux 固定版本升级和数据库备份已验证，2026-12-23 的 readiness 互锁故障触发过自动恢复（见 R69 和历史执行顺序）。该次恢复不能代替可重复的全流程回滚演练；macOS/Windows 宿主实机验收仍待完成。
- **完成标准**：升级可在长时间网络操作下安全重试，数据库可回滚，容器只保留最新镜像，实际版本与发布资产一致。成功升级和故障回滚均须分别记录证据。

## R37 受限账号 `auto` 白名单和原生映射（本地完成）

- **问题**：`auto` 被归一化为空路由名，绕过 `ModelsRestricted` 检查；派发时可能选到目录首个禁用模型，且未应用 public→native 映射。
- **方案**：受限账号的 `auto` 只能从 `EnabledModels` 中选当前可路由成员，并保留 provider-native ID；非受限 wildcard 语义维持原样。
- **验证**：`TestRestrictedAutoOnlySelectsEnabledRoutableModel` 与 `TestAutoModelUsesConcreteModelWhenAccountCannotAutoSelect`。
- **完成标准**：restricted 空 allowlist 或已知目录中无可用 enabled model 时不进入 `auto` 路由，存在合法模型时不把其他目录项发给上游。

## R38 免费模型 quota cooldown 的 executor 路径（本地完成）

- **问题**：Pool 会为确认免费的模型选择 quota-cooled 账号，但 `RetryAfter` 仍返回账号 cooldown，导致 `ChatExecutor.pick` 误返回 429。
- **方案**：仅在确认模型免费且账号只有 quota cooldown 时清除账号级 Retry-After；模型级 cooldown、网关失败和 availability schedule 继续生效。
- **验证**：`TestPickRouteFreeModelSurvivesAccountQuotaCooldown` 覆盖 Pool、Retry-After 与 executor pick。
- **完成标准**：免费路由真实进入 executor，同时付费模型继续得到额度错误。

## R39 force-ready 与 Qoder 附加额度真值（本地完成）

- **问题**：force-ready 会改写上游 quota 的 `Exceeded`、`Remaining`、`Percentage`；只含 AddOn 或 ResourcePackage 的 Qoder quota 可能被当成空快照丢弃。
- **方案**：force-ready 仅让 Pool 的 quota image fail-open，SQLite、事件与账号视图保留 canonical provider facts；以 Qoder bucket presence bit 判断零值额度是否为真实快照。
- **验证**：`TestPersistQuotaForceReadyKeepsUpstreamFacts` 与 `TestFetchProviderQuotaPersistsQoderAuxiliaryBuckets` 覆盖池、SQLite、视图、事件、路由和桶零值。
- **完成标准**：不伪造积分/百分比，同时 force-ready 不因真实零余额退出路由。

## R40 额度包失效与未知单位的恢复判据（本地完成）

- **问题**：package-only quota cooldown 恢复只看 `Remain > 0`，会把过期包、未知 scope 或非 credits 资源当成可用积分；注释也把所有 provider 的 windows 和 packages 误写成独立额度桶。
- **方案**：Windows 存在时以 provider aggregate windows 为权威；只有无 windows 时，明确 `account-fefo`、`credits` 单位且未过期的额度包才能证明仍有容量，兼容历史空单位。
- **验证**：`TestQuotaInfoShowsCapacity` 覆盖有效、过期、未知 scope、非 credit 和混合包。
- **完成标准**：无可靠、未过期积分时保持 cooldown。

## R41 签到状态同步不得伪造 claim 时间（本地完成）

- **问题**：上游只读状态 `already` 会把本次同步时间写入 `LastCheckinAt`。
- **方案**：状态同步仅更新状态、来源与 `LastCheckinSyncedAt`；实际 claim 流程仍写入真实 `LastCheckinAt`。
- **验证**：`TestSyncCheckinStatusAlreadyDoesNotInventCheckinAt`、`TestSyncCheckinStatusAlreadyPreservesPreviousLocalCheckinAt` 与成功 claim 时间断言。
- **完成标准**：上游状态核对不生成签到记录或冒充实际签到时间。

## R42 明确 `model_not_found` 的成员 failover（本地完成）

- **问题**：明确模型不存在的 provider 404 走普通 `invalid_request`，聚合模型不会尝试下一个成员。
- **方案**：只把明确的 model-not-found code/text 分类为 `model_not_available`，generic 404 仍不可 failover。
- **验证**：`TestClassifyExplicitModelNotFoundAllowsFailover` 与 `TestClassifyBare4xxIsInvalidRequestWithoutFailover`。
- **完成标准**：缺失模型可切换到其他成员，不冷却账号，也不扩大所有 404 的重试范围。

## R43 受限 `auto` 的模型级冷却候选选择（本地完成）

- **问题**：`auto` 只解析第一个 enabled model，首模型 cooldown 会挡住同账号的其他健康 allowlisted member。
- **方案**：为受限 `auto` 建立有序 enabled/native 候选；先选择未 model-cooled 的成员，全部冷却时返回最近恢复时刻。
- **验证**：`TestRestrictedAutoOnlySelectsEnabledRoutableModel`、`TestRestrictedAutoUsesShortestModelCooldownWhenAllEnabledModelsAreDown`。
- **完成标准**：不选 allowlist 之外模型，且一个模型 cooldown 不隔离同账号其他已启用成员。

## R44 免费成员的受限 `auto` 额度豁免（本地完成）

- **问题**：quota gate 与派发模型都看字面 `auto`，无法用目录已确认免费成员证明 quota-only cooldown 下仍可服务。
- **方案**：仅账号额度 exhausted/cooling 时，受限 `auto` 在白名单中优先选未 model-cooled 的确认免费成员，并让 quota gate 与 Retry-After 使用一致 free 判定。
- **验证**：`TestRestrictedAutoChoosesConfirmedFreeModelDuringQuotaCooldown`。
- **完成标准**：实际 executor 派发免费成员，认证、gateway 与模型 cooldown 仍保持隔离。

## R45 upstream already 签到结果的调度闭环（本地完成）

- **问题**：状态同步现在只更新 `LastCheckinSyncedAt`，而 schedule 和普通非强制 CheckinAccount 仍只看 `LastCheckinAt`，会重复 claim。
- **方案**：按 provider local day，将 source=upstream、status=already 且 syncedAt 为当天视为已完成；next day 可正常调度，force 仍可显式触发。
- **验证**：`TestCheckinScheduleUsesUpstreamAlreadySyncWithoutClaimTimestamp`、`TestCheckinAlreadyConfirmedByStatusSyncDoesNotClaimAgain`。
- **完成标准**：当天只读确认不会触发重复 claim 或生成伪造本地时间。

## R46 同账号 Probe gate 与 lifecycle generation fence（本地完成）

- **问题**：人工、启动和自动 Probe 可并发，旧响应晚到后覆盖新 Pool/store 健康状态；Stop/Restart 也可被旧 Probe 结果污染。
- **方案**：按账号的 context-aware gate 串行 Probe 和短状态提交；Stop/Restart/Delete 推进 generation，lease 失效；gate 由引用计数自动清理。
- **验证**：覆盖自动失败/人工成功反序、人工恢复时跳过自动 Probe、等待取消、Stop/Restart fence、gate 回收、`go test -race ./internal/runtime`。
- **完成标准**：不持有全局锁进行网络 IO，同账号健康写入有序，取消和生命周期事件会阻止过期结果落盘。

## R47 sticky 逃逸地域范围与 Acquire attempt 记账（本地完成）

- **问题**：容量逃逸可从 sticky provider/region 改换账号池范围；Pick 后、Acquire 前发生并发竞争时会先消费 attempt 和 escape 状态。
- **方案**：容量逃逸限制在 same provider+region，冷却逃逸限制在 same region。`selectNext` 只选候选，Acquire 成功后由 `beginAttempt` 提交 attempt、pin 和逃逸统计。
- **验证**：`TestChatNonStreamSessionAffinityCapacityStaysInProviderRegion`、`TestChatNonStreamSessionAffinityCooldownEscapeStaysInRegion`、`TestRouteLoopAcquireRaceReturnsCapacityWithoutConsumingAttempt`。
- **完成标准**：Qoder global 不会因容量/冷却切到 Qoder CN；输掉最后槽位竞争的请求仍得到既有 capacity 429，不伪报 502。

## R48 完整 SSE frame 与多行 data 语义（本地完成）

- **问题**：首事件 Probe 在第一条 `data:` 后立即判定，OpenAI relay 逐行统计和归一化，原生 Anthropic relay 逐行观察；多行 JSON 被拆开后可能漏掉 usage、finish reason、工具调用或终止错误。
- **方案**：按空行边界处理完整事件并合并全部 data 行；单行热路径不做额外 JSON 校验，多行有效 JSON 只解析一次。无需改写时保留原始行，工具参数、工具名或错误输出需要改写时才重组。
- **验证**：`TestProbeStreamBodyInlineClassifiesMultilineErrorData`、`TestChatStreamProxyFailsOverMultilineErrorData`、`TestRelayOpenAIStreamCollectsMultilineUsageAndFinishReason`、`TestRelayOpenAIStreamNormalizesMultilineToolCallFrame`、`TestRelayNativeAnthropicStreamCollectsMultilineUsageAndStop`、`TestRelayNativeAnthropicStreamClassifiesMultilineError`。
- **完成标准**：多行首事件可触发 failover；OpenAI 与原生 Anthropic 的跨行 usage、finish reason、工具字段和终止错误正确识别；普通单行流的吞吐与分配不回退。

## R49 健康额度定期复验与签到写入排序（本地完成）

- **问题**：非 exhausted 的健康 quota 快照从未定期复验，上游耗尽后仍可能继续路由付费模型；Qoder 签到后的强制积分读取绕过 quota gate，且只读签到状态可在真实 claim 完成后把旧 pending 写回。
- **方案**：支持 quota 的 provider 每 30 分钟复验健康快照，耗尽路径沿用原退避阶梯；签到强制读取加入同一 quota gate；真实 claim 开始时推进 check-in epoch，状态 Probe 仅在 epoch 未变化且没有 claim 运行时提交。
- **验证**：`TestRefreshStaleQuotaRefreshesOldHealthySnapshot`、`TestForcedCheckinQuotaWaitsForQuotaGate`、`TestForcedCheckinQuotaCancellationDoesNotProbe`、`TestCheckinStatusCannotOverwriteClaimAfterLastRead`。
- **完成标准**：真实积分不会被旧采样覆盖，健康快照及时发现耗尽，状态同步和真实 claim 有明确先后顺序。

## R50 冷目录非阻塞读取与版本竞态围栏（本地完成）

- **问题**：无 L0 目录的账号首次读取会同步访问上游，失败后下一次读取继续绕过退避；目录请求期间发生 versionfeed 提升时，旧响应会在返回后读取新版本并把旧目录标成最新。
- **方案**：所有普通目录读取只调度 coalesced 后台填充，失败写入同一 retry gate 并通过 Status 暴露；目录按请求开始前的 identity 打戳，频道在请求期间出现或改变时保持 stale，等待后续权威刷新。
- **验证**：`TestCatalogAccountGetMissingL0FailsInBackgroundWithoutBlocking`、`TestCatalogRefreshStampsVersionSelectedBeforeUpstreamCall`、`TestCatalogIdentityStaleWhenLiveVersionAppearedAfterStamp`。
- **完成标准**：冷账号读取不阻塞控制台，连续失败不会每次探测，旧版本响应无法伪装成新版本目录。

## R51 quota Windows 与 package 明细优先级（本地完成）

- **问题**：运行时 helper 的注释把所有 Windows/packages 都写成互相独立的桶，但 QwenWork 由同一 wallet rows 生成窗口聚合和 package 明细，MiniMaxCode 的 packages 则来自 best-effort details endpoint。
- **方案**：显式记录 provider-neutral 的优先规则。若 Windows 存在，以 provider aggregate windows 为权威；只有无 windows 时才用明确 account-fefo `credits` package 及有效期恢复 quota cooldown，兼容历史空单位。
- **验证**：`TestQuotaInfoShowsCapacity` 增加窗口正值/过期 package 与窗口耗尽/正值 package 两种冲突样例。
- **完成标准**：注释、测试和 provider 构造语义一致，不让可选明细阻止有效 aggregate quota，也不让 package 单独推翻耗尽窗口。

## R52 聚合目录跟随当前文档成员（本地完成）

- **问题**：文档驱动的聚合在运行时从当前 pipeline document 收集成员，目录投影却优先使用 SQLite 中的 `Members` 快照。嵌套聚合更新后，快照会过期；纯文档聚合也可能从普通目录中消失。目录还可能把聚合配置的 reasoning level 广告给不支持该 level 的成员。
- **方案**：有文档时用 `route.CollectPipeline` 解析当前可达成员，只有无文档的旧式聚合才使用持久化 `Members`。无效文档不回退到旧快照；聚合 reasoning 只保留所有已解析成员共同声明的 level。数值 override 保持既有语义。
- **验证**：`TestMergeAggregationModelsUsesDocumentInsteadOfStaleMembers`、`TestMergeAggregationModelsIncludesDocumentOnlyAggregation`、`TestAggregationKeyModelsUsesDocumentMembersForGrantsAndCapabilities`、`TestAggregationCatalogDoesNotFallBackFromInvalidDocument`、`TestMergeAggregationModelsConstrainsConfiguredReasoningToMembers`；`go test ./...`、`go test -race ./internal/control`、`go vet ./internal/control` 通过。
- **完成标准**：普通目录、key 目录、成员隐藏和 grant 过滤以同一份当前可达成员为准，reasoning 不超出成员能力交集。

## R53 固定版本刷新同步 release target SHA（部署完成）

- **问题**：固定版本 refresh 会移动 release tag 并更新 body build marker，但 GitHub Release `targetCommitish` 仍保留旧 commit。
- **方案**：每次 `gh release edit` 同时设置 `--target "$RELEASE_SHA"`；build time 由 prepare job 生成一次并供 updater assets、容器和 release notes 共用。
- **验证**：`v0.8.20` refresh run `51282862565` 成功，release tag、target metadata、build SHA/time marker 均指向 `84be412b245834de9df1adf2af1e3ac9b1612354`，build time 为 `2026-12-23T08:07:19Z`。
- **完成标准**：tag、GitHub Release metadata、updater build marker 与容器 build info 指向同一次构建。

## R54 无刷新时间的旧目录由控制台触发填充（本地完成）

- **问题**：普通控制台目录读取把有内容但 `ModelsAt` 为零的 legacy L0 当作永久新鲜。runtime 请求路径会触发更新，但当周期刷新关闭且没有推理请求时，console read 不会自行调度刷新。
- **方案**：在 TTL 有效时把零时间戳视为过期快照，通过既有非阻塞 coalesced fill 和失败退避刷新，保留现有模型投影供当前读取立即返回。
- **验证**：`TestCatalogAccountGetSchedulesPopulatedLegacyL0WithoutTimestamp` 覆盖实际账户目录读取、回调目标、非强制模式与立即返回；更新 `TestCatalogLazyPoolGetDoesNotBlockOnMissingL0` 的 fresh fixture 使用真实时间戳；`go test ./internal/control` 通过。
- **完成标准**：legacy catalog freshness 未知时，console read 触发有界后台刷新且不等待上游响应。

## R55 真实 TLS 证书错误不跨账号重试（本地完成）

- **问题**：`net/http` 把 x509 trust/hostname verification error 包装为 `*url.Error`。分类器先命中通用 transport 分支，错误会被标成可切换账号的 `upstream_unreachable`，尽管所有账号共享同一个系统信任库。
- **方案**：先识别 `providers.IsTLSVerifyError` 并返回 terminal `tls_verify_failed`，再处理可 failover 的一般 transport error。
- **验证**：`TestClassifyErrorRealHTTPX509VerifyIsTerminal` 使用真实 `httptest.NewTLSServer` 证书错误；`TestChatNonStreamTLSVerifyTriesOnlyOneAccount` 断言只记一次 attempt、不访问第二账号；`go test ./internal/executor` 通过。
- **完成标准**：证书校验错误明确停止 failover，临时 dial/reset/handshake transport error 仍保持无冷却 failover。

## R56 非流式在途尝试受路由总时限约束（本地完成）

- **问题**：route wall-clock 只在选择候选和判断 failover 时读取；最后一个已开始的非流式 provider attempt 仍可等待自己的 15 分钟上限。
- **方案**：为非流式 route walk 建立整体 deadline，并使 worker 与 in-process attempt 从该 context 派生；route deadline 返回独立 `route_deadline` 分类，不标记账号冷却。保留调用方 cancellation/deadline 的原有语义。
- **验证**：`TestChatNonStreamRouteDeadlineCancelsAttemptWithoutCoolingAccount` 使用阻塞 in-process adapter，验证 route deadline 取消在途请求且账号时钟不变。
- **完成标准**：非流式 provider attempt 在剩余路由预算结束时退出，客户端取消仍单独识别；provider 无法响应 context cancellation 属于 adapter 契约缺口。

## R57 额度探测不清除探测期间新写入的冷却（本地完成）

- **问题**：旧的正余额 probe 可在请求路径后来写入额度冷却后清除该冷却，probe gate 只序列化 quota fetch，不覆盖 `MarkClassified`。
- **方案**：Pool 为 upstream account quota cooldown 维护独立 generation；quota probe 在网络请求前采样，完成后在同一 Pool 锁内核对 generation 并清除。
- **验证**：`TestPositiveQuotaProbeCannotClearNewerQuotaCooldown` 用 barrier prober 验证旧正样本保留新冷却，后续正样本可以恢复账号。
- **完成标准**：generation 不一致时不执行冷却清除；gateway 与模型级冷却继续保留原语义。

## R58 Native Responses 保留聚合 fallback 预算（本地完成）

- **问题**：严格 Native Responses 候选过滤后以账号数量重算尝试次数，丢失 `AllowFallbacks=false`、`MaxAttempts` 与同账号多成员预算。
- **方案**：native-capable 候选过滤后重新使用 AggregatePlan 的 `(account, member)` 预算和 priority-tier 上限。
- **验证**：`TestNativeResponsesRequiredHonorsAggregateFallbackAndAttemptLimits`、`TestNativeResponsesRequiredCanRetryAnotherMemberOnSameAccount`。
- **完成标准**：协议能力过滤不改变逻辑模型配置的尝试上限，且同账号可按配置尝试不同成员。

## R59 aggregation-only key 接受 slash logical ID（本地完成）

- **问题**：只接受聚合模型的 key 在聚合 resolver 前处理 provider prefix，逻辑 ID 如 `workbuddy/team-model` 被拒绝或错误当成 provider route。
- **方案**：aggregation-key 请求先按精确 ID 查聚合 resolver，命中后保留逻辑模型并清除 provider prefix 路由解释。
- **验证**：`TestPrepareAggregationOnlyKeyAcceptsSlashLogicalID`。
- **完成标准**：有效 slash-named aggregate ID 可准备 route plan，未命中的 ID 仍返回 `model_not_aggregated`。

## R60 目录保留明确声明的 `auto` 模型（本地完成）

- **问题**：`Pool.MergeCatalog` 无条件过滤 canonical `auto`，即使 provider 明确将其作为 public/native routing declaration。
- **方案**：根据 `PublicModel` 是否明确声明 `auto` 决定是否保留条目；显示名为 Auto 的普通目录项不改变 `auto` 路由，免费模型列表也不将 `auto` 视为免费具体模型。
- **验证**：`TestMergeCatalogPreservesOnlyDeclaredAutoModel`。
- **完成标准**：只保留实际 `PublicModel=auto` 声明，避免 display label 产生错误 alias。

## R61 SSE message heartbeat 不按错误处理（本地完成）

- **问题**：首事件探测将没有 `choices` 但含顶层 `message` 的 `type=message` keepalive 判为上游错误。
- **方案**：对明确的 `type=message` heartbeat 不启用弱 message-only error heuristic；结构化 error/status/code 仍走强判据。
- **验证**：`TestProbeFrameFailurePreservesMessageHeartbeat`；保留完整 SSE frame 和多行 data 识别测试。
- **完成标准**：heartbeat 被原样交给 relay，结构化错误 failover 语义不回退。

## R62 旧签到 URL 可进入控制台重定向（本地完成）

- **问题**：前端 `/checkins` 已重定向至 `/accounts`，但 server SPA allowlist 返回 404。
- **方案**：在 server shell allowlist 加入旧路径并扩展 shell header 测试。
- **验证**：`TestConsoleShellIsNoCache` 现在覆盖 `/checkins`。
- **完成标准**：旧 URL 返回 SPA shell，由前端完成到账号页的重定向。

## R63 updater 以 readiness 验证更新结果（本地完成）

- **问题**：更新器用总是可返回 200 的 `/health` liveness 判断更新成功，未核验 SQLite readiness 或 maintenance 状态。
- **方案**：默认探测 `/ready` 并要求 `ready=true` 和版本匹配；兼容旧 `--health-url .../health` 参数并规范化为 readiness URL，安装脚本改用 `--readiness-url`。
- **验证**：`TestExecutorRequiresReadinessAfterLivenessSucceeds`，以及 `go test ./internal/updater ./cmd/updater`。
- **完成标准**：新旧 launcher 均检查 readiness，未就绪或版本不匹配时进入既有失败回滚流程。

## R64 受限 `auto` 额度阻塞时选择确认免费的成员（本地完成）

- **问题**：付费额度被 exceeded、credit/percent floor 或可信 FEFO 包耗尽阻止时，受限 `auto` 可能无法选择该账号中已确认免费的 enabled member；Quota 快照为空但账号处于 upstream quota cooldown 时也会放弃免费候选。
- **方案**：只有在明确付费 quota blocker 存在时，允许受限 `auto` 从 key-enabled、目录确认免费的成员中路由；使用实际 native model 做 cooldown 与定价判断，免费 member 冷却时不回退到付费 member。
- **验证**：`TestRestrictedAutoChoosesConfirmedFreeModelForPaidQuotaBlocks`、`TestRestrictedAutoNeedsEnabledCatalogConfirmedFreeMember`、`TestRestrictedAutoDoesNotFallBackToPaidWhenFreeMemberIsCooling`。
- **完成标准**：free fallback 仅绕过 paid quota blocker，未知定价、allowlist 外成员和付费模型继续被挡住。

## R65 WorkBuddy 6004 使用供应商重置窗口（已完成）

- **问题**：WorkBuddy 6004 已在报文中给出模型级重置时间，但执行器把所有显式 Retry-After 统一压到十分钟；软重启还会恢复成同一通用上限。
- **方案**：对 WorkBuddy 6004 使用单独的有界供应商窗口，Hard 失败不沿普通指数退避继续放大；持久化恢复同样识别该上游重置语义。
- **验证**：`TestClassifyWorkBuddyResetPreservesAuthoritativeWindow`、`TestHardRateLimitDoesNotEscalateAuthoritativeCooldown`、`TestRestoreClampsRateLimitCooldownAndPreservesOtherKinds`。
- **完成标准**：限流只影响对应模型，重置前不重复烧请求，兄弟模型继续可路由。

## R66 晚到流失败记录实际尝试模型（已完成）

- **问题**：聚合请求在返回响应头后失败时，网关只持有公开逻辑模型；直接用它写冷却会误伤整个聚合组。
- **方案**：`StreamResult` 携带实际供应商模型，worker、in-process、Native Responses 收集失败和 gateway relay 失败均优先使用该值。
- **验证**：`TestAggregateLateStreamFailureCoolsAttemptedMemberModel`、`TestAggregateInProcessStreamResultCarriesMemberModel`、`TestNativeResponsesLateCollectionFailureCoolsAttemptedMemberModel`、gateway attempted-model 回归测试。
- **完成标准**：只冷却实际失败的成员模型，不冷却逻辑模型或其他成员。

## R67 updater 状态持久化与重启恢复（已完成）

- **问题**：应用或 updater 在准备、重建、回滚中重启时，内存中的 maintenance/operation 状态会丢失，存在 fail-open 或重复 apply 风险。
- **方案**：在异步执行前原子持久化状态；启动时恢复 host 状态；带备份路径的中断任务保持 fail-closed；状态文件写失败时拒绝破坏性操作。应用启动在暴露 HTTP 前协调 maintenance 与重试监控。
- **验证**：updater lifecycle、状态持久化失败、中断恢复、app 启动恢复测试；`go test -race ./internal/update ./internal/updater ./internal/app` 与 `go vet` 通过。
- **完成标准**：重启不会把仍在 apply 的实例误判为可接流量，也不会在状态不可证明时重复更新。

## R68 账号卡片区分账号级与模型级错误（已完成）

- **问题**：账号行只有一个 `last_error`，卡片无条件用红色危险条显示；模型级限流结束后旧错误仍像整账号故障。
- **方案**：只有账号级冷却或账号故障显示危险态；模型级错误仅在对应模型仍有活动冷却时显示为警告并列出模型；过期历史错误不再渲染。
- **验证**：`accountState.test.ts` 覆盖活动模型错误、过期模型错误和账号级错误。
- **完成标准**：卡片不会因为一个模型瞬时限流而误导操作者认为整个账号不可用。

## R69 updater readiness 检查与重启维护状态避免互锁（已完成）

- **问题**：新容器启动时把 host updater 的 `recreating/checking/rolling_back` 当成持久 maintenance，而 updater 正在等待 `/ready=true`，更新和回滚都可能永久互锁。直接解除 maintenance 又会放行 `/api/*`、`/v1/*`，回滚恢复 SQLite 备份时可能丢失期间接受的写入。
- **方案**：拆分业务流量门禁与 updater 探测门禁：`Maintenance` 在整个 apply 期间继续拦截业务流量，`UpdateProbe` 仅在启动 health-check/rollback 阶段允许 `/ready` 在校验 SQLite 依赖后返回 200。启动监控覆盖终态、`ready_to_apply`、`interrupted`、重启失败、`unknown`、JobID 错配、空 JobID 取消与回滚；终态后清理两个门禁和 Running。`image_ready` 纳入活跃状态，终态后的陈旧状态观察被忽略；容器已重建但回滚失败时保持 `interrupted`，不误报终态 `failed`。
- **验证**：`TestRestoreStatusAllowsUpdaterProbeWhileBlockingTraffic`、`TestRestoreStatusHealthCheckFailsClosedOnUpdaterRestart`、`TestRestoreStatusHealthCheckFailsClosedOnRestartFailure`、`TestRestoreStatusHealthCheckCancelsWhenUpdaterBecomesIdle`、`TestRestoreStatusHealthCheckFailsClosedOnMismatchedJobAndRecovers`、`TestRestoreStatusHealthCheckFailsClosedOnUnknownAndKeepsMonitoring`、`TestRestoreStatusRollingBackAllowsProbeThenUnblocksAfterRollback`、`TestRestoreStatusKeepsMaintenanceForImageReadyApply`、`TestObserveAgentStatusKeepsTrafficBlockedAndProbeOpenDuringHealthCheck`、`TestObserveAgentStatusIgnoresStaleActiveStatusAfterTerminal`、`TestReadyProbeAllowsUpdaterProbeWhileTrafficStaysBlocked`、`TestServiceRestoresInterruptedImageReadyApplyAsFailClosed`、`TestServiceKeepsApplyFailClosedWhenRollbackFails`，以及相关 race 与 vet。
- **完成标准**：updater 检查期间 `/ready` 可完成版本与依赖校验，但业务请求始终被 503 拦截；真正的中断/未知 apply 保持 fail-closed，成功或已验证回滚后恢复流量。
- **生产验收**：2026-12-23 在生产执行 `babd2bd2` 托管 refresh；`checking` 阶段 `/ready=200 (maintenance=true)` 且 `/v1/models=503`，`succeeded` 后 `/ready=200 (maintenance=false)`、`/v1/models=401`，容器 healthy，备份 `qoder-20261223T161013.017296017Z.db` 存在，镜像仅保留 `ghcr.io/guyu233/cli2api:v0.8.20`。

## R70 固定版本 refresh 累计发布说明（已完成）

- **问题**：固定版本 refresh 只用当前 `changelog/unreleased/` 替换 GitHub Release body 和 `CHANGELOG.md` 同版本段落，导致先前 refresh 的用户可见说明被覆盖。
- **方案**：`extract-for-release` 在目标版本已归档时合并已有段落与本次 fragments，对相同 bullet 去重，并重新校验双语 bullet 数量；新版本和空 fragments 的既有行为保持不变。
- **验证**：`python scripts/release-notes.py self-test` 覆盖同版本累计、去重与归档；`validate` 和 `extract-for-release v0.8.20` 通过。
- **完成标准**：同一版本再次发布时，Release body 与归档段落同时保留旧说明和新增说明，且不会重复相同条目。

## R71 请求指标口径统一、路由契约测试与网关基线（已完成）

- **问题**：`/api/logs/stats` 与 `/api/logs/usage` 的 `success_rate` 定义不同（前者只算完成请求，后者把 incomplete 与 canceled 都算作成功），同一窗口在两个接口给出不同数字；`docs/CONTRACT.md` 与 `internal/contract` 只覆盖四个入口，缺少 embeddings / Gemini 路由、各协议错误信封与控制台鉴权范围的行为断言；没有可复现的端到端网关基线。
- **方案**：保留 `success_rate` 原义，新增两端共用的 `completion_rate`（完成请求数 / 未取消请求数），usage totals 补充 `ok` / `incomplete` / `canceled`；用真实 HTTP 请求补齐网关路由、协议错误信封与控制台鉴权范围的契约测试，并把冻结契约文档补全到全部已注册入口；新增端到端网关基准（账号 × 并发 × 工作负载，进程内模拟上游）并在 `docs/PERF.md` 记录基线、矩阵与时钟限制。
- **验证**：`TestRequestStatusMetricsAgreeAcrossEndpoints`、`TestRequestStatusMetricsHandleCancelOnlyAndEmptyWindows`、`TestRequestCompletionRateExcludesCancelsFromDenominator`、contract 的 live route 测试、`BenchmarkGatewayEndToEnd`。
- **完成标准**：两个指标接口在同一窗口给出一致的 `completion_rate`，`success_rate` 语义不变；契约文档与测试覆盖全部已注册入口；基线可复现并记录在 `docs/PERF.md`。

## R72 非流式 Responses 单次生成、bridge 降级与路由总时限（已完成）

- **问题**：非流式 Responses 走 preferred native 路径时，若选中账号没有原生能力或 adapter 返回 `ErrUnsupported`，executor 会先发一条 chat 流再关闭并返回 `ErrUnsupported`，网关随后再发一次 `ChatNonStream`——同一次请求产生两次上游生成，并把会话绑定到没有真正服务的账号。混合账号池中只要存在 Anthropic-native 候选，网关就强制走 bridge，并在请求无法无损转换时整体拒绝，即使还有 native Responses 账号可用。Responses → Anthropic 非流式 bridge 没有路由总时限，慢 attempt 会一直等到 `NonStreamTimeout`，并按上游失败给账号加冷却。
- **方案**：新增 `nativeResponsesPreferredNonStream` 模式：非流式路径在获取并发名额和开始 attempt 之前检查候选的原生能力，adapter 返回 `ErrUnsupported` 时不再回退 chat 流；网关在 bridge 转换失败时跳过 bridge，仅当请求既不能翻译成 chat、又没有 native Responses 路由时才返回 `unsupported_capability`；非流式 bridge 使用路由 deadline context，预算耗尽归类为 `route_deadline` 且不加冷却，流式 bridge 在预算耗尽后不再开始新的 attempt。
- **验证**：`TestNativeResponsesNonStreamSkipsChatCallForNonNativeAccount`、`TestNativeResponsesNonStreamDoesNotFallBackToChatStreamWhenAdapterRejectsNative`、`TestNativeResponsesNonStreamKeepsSingleNativeGeneration`、`TestResponsesNonStreamFallbackGeneratesOnce`、`TestResponsesMixedPoolServesNativeResponsesWhenAnthropicBridgeCannotConvert`、`TestResponsesMixedPoolUsesAnthropicBridgeWhenConvertible`、`TestNativeAnthropicResponsesNonStreamHonorsRouteDeadline`、`TestNativeAnthropicResponsesStreamStopsWhenRouteBudgetExpired`。
- **完成标准**：正常回退只产生一次上游生成；无法无损转换的请求不再被整体拒绝；bridge 在路由预算耗尽时停止且不冷却账号；流式路径行为不变。

## R73 OpenAI Chat 流完成状态与诊断（已完成）

- **问题**：网关把收到 `[DONE]` 等同于模型正常完成；终止顺序错误（`[DONE]` 先于结束原因或先于有效输出）、空流或仅用量帧的流可能被当作成功，客户端随即报错并重试。已有的流诊断日志没有显示结束原因和有效输出标志，难以定位异常发生在哪一层。旧兼容行为中，带可见输出但缺少 `finish_reason` 且以 `[DONE]` 收尾的流仍应保持成功。
- **方案**：OpenAI Chat relay 要求 `[DONE]` 之前已经观察到可见正文、推理或工具输出；若 `finish_reason` 出现在 `[DONE]` 之后、终止流为空或只有用量帧，则返回 `upstream_stream_incomplete` 并保留结构化流内错误。保留合法的缺失 `[DONE]` 收尾兼容路径（仅在已观察到有效输出和结束原因且工具参数完整时补齐），也保留“有可见输出、无 `finish_reason`、有 `[DONE]`”的旧客户端兼容路径。工具帧被归并或改写时仍以原始帧判断有效输出，避免 `tool_calls` 与 `finish_reason` 同帧时误判为空流。记录上游 `[DONE]`、网关补发 `[DONE]`、结束原因、有效输出、结束顺序、错误帧写入结果和中断来源；提交后失败不重放或拼接已发送内容。`upstream_stream_incomplete` 清除 sticky 绑定，并对实际尝试的账号/模型加 30 秒模型级冷却，使后续客户端重试可选到备用线路而不影响同账号其他模型。
- **验证**：`TestRelayOpenAIStreamRequiresOrderedOutputFinishAndDone` 覆盖正常完成、缺结束原因但有输出、`[DONE]` 先于结束原因、`[DONE]` 先于输出、空终止流、无输出的结束帧和只有用量的结束流；`TestRelayOpenAIStreamToolCallWithFinishInSameChunk` 覆盖工具调用与结束原因同帧；`TestIncompleteStreamQuarantinesOnlyAttemptedModelAndForgetsSticky` 验证重试路由到备用账号且同账号其他模型不受影响；结束来源与实际写入结果有独立断言。现有 finish-reason 与 usage 同帧、工具流和多协议终态测试保持通过。
- **限制**：本地可证明网关记录与发送行为；线上两次事件中缺少结束原因究竟来自上游、代理还是客户端解析，仍需对应原始结束帧诊断，当前未对生产做改动。

## R74 Responses 流事件与终止诊断（本地完成）

- 原生 Responses 与 Chat 转换路径记录上游读取字节数、帧数、最后事件和终止来源。原生路径支持从 JSON `type` 读取事件名。文本、推理与工具调用均可计入模型输出。
- Responses 网关在实际尝试写入错误帧后记录写入结果。原生 `response.incomplete` 仍按上游截断处理，原生流提前断开仍返回 `upstream_stream_incomplete`。
- 回归测试覆盖原生流完成、合法截断、失败、断流、信封帧、推理与工具输出，以及转换流正常终止、遗漏终帧和错误帧写入失败的诊断。
- Chat 和 Responses 的会话标识复用媒体校验已经解码的顶层成员。400 条消息基准同时计入媒体校验与会话提取，耗时中位数从 1.675 ms 降至 1.412 ms，每次操作的分配量从 622.3 KiB 降至 565.6 KiB。数据来自 Windows amd64、Go 1.26.12、`GOGC=off` 的七次对照测量。

## 历史执行顺序

R11–R17 已合入 `main` 并有相应测试或视觉记录。R36 的跨平台宿主验收仍待完成，线上自动回滚在 2026-12-23 的 readiness 互锁故障中实际触发并恢复健康，同一版本修复随后通过生产托管 refresh 验收。R56–R69 已合入 `main` 并通过 CI，R69–R70 随 `v0.8.20` refresh 发布。R71–R73 经 #122 合入 `main`。

## 不在本计划内

- 重跑 `docs/REFACTORING.md` 的 S00–S15 包拆分（已完成，重跑只会产生噪音）。
- 引入 Redis / PostgreSQL / 多租户 / 计费（见 `docs/ARCHITECTURE_TARGET.md` §3）。
