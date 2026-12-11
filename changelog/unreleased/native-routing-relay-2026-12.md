### English

- Failover now exhausts every eligible account by default. `QODER_MAX_RETRY_ACCOUNTS=0` means "all candidates", a dial/TLS/reset failure moves to the next account without cooling it, and aggregated pools treat `max_attempts=0` as exhaustive.
- Added optional native chat-completions and Anthropic Messages relays. An adapter whose upstream speaks the same wire keeps the client's original body (unknown members, item order, tool/reasoning fields, cache_control, documents); cross-protocol requests return `ErrUnsupported` and fall back to the translation path. Native non-stream replies keep unknown top-level and nested fields.
- Streaming and buffered attempts share one safety layer: response-head deadline, per-read stream idle timer and a separate non-stream total deadline. A relay error after headers no longer tears down the connection, client cancellation is distinguished from an attempt timeout, and an adapter panic becomes one failover-classified attempt.
- Translation parity: Anthropic document blocks, server-tool blocks, `top_k` and extended thinking survive the chat conversion; tool names are normalized once and restored in replies, including replayed calls without declarations; OpenAI `file` parts, Responses tool images and `content_filter` map to their Anthropic counterparts.
- Catalog routing: lazy one-shot refresh on an explicit model miss, `/api/models/coverage`, proven models kept in `/v1/models`, and dangling aliases fall back to the native model ID instead of becoming an accidental `auto` alias. The literal `auto` model falls back to the account's first concrete catalog model.
- Model pool editors keep a multi-account member as one provider card and label logical models separately from catalog models.
- Custom endpoints gain first-byte (60s), stream-idle (90s) and non-stream total (15m) deadlines.

### 中文

- 故障转移默认穷尽所有可服务账号：`QODER_MAX_RETRY_ACCOUNTS=0` 表示全部候选；dial/TLS/连接重置会换下一个账号且不冷却；聚合调度组的 `max_attempts=0` 同样表示穷尽。
- 新增可选的 chat-completions 与 Anthropic Messages 原生直通：上游同协议时保留客户端原始 body（未知字段、消息顺序、工具/推理字段、cache_control、document）；跨协议请求返回 `ErrUnsupported` 并回退翻译路径。原生非流式回写保留未知的顶层与嵌套字段。
- 流式与缓冲尝试共用一套安全层：响应头截止时间、按读取重置的流空闲计时器和独立的非流式总时限；已发出响应头后的转发错误不再中断连接，客户端取消与单次尝试超时分开判断，adapter panic 收敛为一次可故障转移的失败。
- 翻译对齐：Anthropic document 块、服务端工具块、`top_k` 与扩展 thinking 可穿过 chat 转换；工具名统一清洗并在响应中还原，包含没有声明的重放调用；OpenAI `file`、Responses 工具图片和 `content_filter` 映射到对应的 Anthropic 结构。
- 目录路由：显式模型未命中时做一次性懒刷新，新增 `/api/models/coverage`，`/v1/models` 保留账号实际服务过的模型，悬空别名回退原生 ID 而不再变成指向 `auto` 的幽灵别名；字面 `auto` 在账号未声明时回退到目录首个具体模型。
- 模型池编辑器把一个多账号成员保持为一张供应商卡片，并把逻辑模型与目录模型分开标注。
- 自定义端点增加首字节 60s、流空闲 90s、非流式整体 15m 三层超时。
