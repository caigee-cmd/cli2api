### English

- Harness session ids now survive compaction: the gateway also reads `X-Claude-Code-Session-Id`, the session id inside Claude Code `metadata.user_id`, Codex `Session-Id`/`X-Http-Session-Id` style headers, and `prompt_cache_key`, so follow-up turns stay on the same account and keep the provider prompt cache warm.
- Native Anthropic relays now forward the client's original Messages body instead of the internally rebuilt copy, preserving `cache_control`, `metadata`, thinking blocks, and tool-use history byte-for-byte for prefix caching.
- Anthropic stream and non-stream replies now report real input, output, cache-read, and cache-write usage in the request log, and native OpenAI chat / Responses replies fall back to cached-token aliases so cache-hit metrics no longer show zero.
- Routing picks are about twice as fast: the hot path only builds the candidate fields the selected strategy reads, skips model-cooldown normalization when no cooldown exists, and canonicalizes already-lowercase ASCII model ids without allocating.
- Console web UI hardening: API keys stay in sync across tabs, stale overview / model-catalog responses can no longer overwrite newer state or leak paged results into the unpaged cache, the live poller skips overlapping requests, and network failures surface a readable error message.
- Dead-code cleanup: retired shadow-engine and legacy SSE/qoder helpers plus provider test shims were removed or moved into `_test.go` files; the remaining `deadcode` inventory is documented in `docs/deadcode-allowlist.md` and covered by package tests.

### 中文

- 会话标识在压缩后仍能延续：网关新增识别 `X-Claude-Code-Session-Id`、Claude Code `metadata.user_id` 里的 session id、Codex `Session-Id`/`X-Http-Session-Id` 等请求头以及 `prompt_cache_key`，让后续轮次继续落在同一账号，保住供应商侧 prompt 缓存。
- 原生 Anthropic 转发改为原样发送客户端的 Messages 请求体，而不再发送内部重建的副本，`cache_control`、`metadata`、thinking block 与多轮 tool-use 历史逐字节保留，避免前缀缓存被打断。
- Anthropic 流式与非流式响应现在会把真实的输入、输出、缓存读取与缓存写入用量写入请求日志；原生 OpenAI chat / Responses 响应也会回退读取各种 cached token 字段，缓存命中指标不再显示为 0。
- 选号热路径提速约一倍：只构造当前策略实际读取的候选字段；没有冷却记录时跳过模型冷却归一化；已规范化的小写 ASCII 模型 ID 直接返回、不再分配内存。
- 控制台前端加固：API 密钥在多个标签页之间自动同步；过期的概览 / 模型目录响应不会覆盖更新的状态，分页结果也不会污染未分页缓存；实时轮询在上一次请求未返回时跳过本轮；网络故障会显示更清晰的错误提示。
- 死代码清理：移除已退役的 shadow 引擎、旧版 qoder SSE 读取器及供应商测试桩（或迁入 `_test.go`），剩余 `deadcode` 清单已在 `docs/deadcode-allowlist.md` 中逐类说明并由各包测试覆盖。