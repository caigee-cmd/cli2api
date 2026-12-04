### English

- Add a provider-neutral tool-call contract shared by Chat Completions, Anthropic Messages, and Responses. Tool declarations, `tool_choice`, parallel limits, argument parsing, call identity, terminal state, and finish reasons are validated once instead of per adapter.
- Reject malformed, truncated, or undeclared tool calls before any success frame or buffered assistant message is written. A partial argument buffer, a violated `required`/`named`/`none` choice, or a missing terminal frame now becomes a structured error.
- Route tool requests only to providers that can enforce the requested choice, strict schema, and `parallel_tool_calls: false`. Plain and aggregation routing share the same gate, so an incapable member is skipped before an account is reserved.
- A model whose live catalog entry declares `supports_tool_use: false` is excluded from tool routing even when its provider family supports tools.
- Buffer native Responses tool events until the terminal response passes validation. Validate every buffered tool frame, not only the terminal snapshot: a completed frame with missing arguments is rejected even when the terminal repairs it, and an incomplete turn never releases a tool call.
- Build one immutable native Responses delivery plan from the visible stream and terminal snapshot. Call identity, tool type, name, completed arguments, output position, `tool_choice`, parallel limits, `required`/`named`/`none`, and call caps must reconcile before any buffered tool suffix is written; stream-only calls, terminal-only calls beyond a streamed set, identity changes, and strict JSON argument defects reject the whole suffix.
- Render non-stream Chat Completions from the canonical turn, so a truncated turn keeps its text and `finish_reason: length` but never exposes `tool_calls`.
- Validate buffered Chat and native Responses tool results before recording a dispatch as successful, so an upstream that ignores `tool_choice` becomes a 502 `invalid_upstream_tool_call` attempt error instead of an `ok` record.
- Write at most one downstream failure terminal for compatibility Messages and Responses streams; when the relay has already written the structured error, the handler no longer appends a second one.
- Non-stream Messages and Responses now build their text and tool-call items through `RenderMessagesBlocks` / `RenderResponsesItems`, so a successful response is rendered from the canonical turn rather than an independent gateway merger.
- Fix provider dialects: stable call IDs in WorkBuddy/Trae, native Devin `tool_choice`, Qoder error and same-frame text preservation, MiniMaxCode block-index arguments, Codex/Meta failure and tool terminal mapping, Zhipu/Kimi/OpenCode terminal checks, and OpenCode choice mapping across Chat, Messages, and Responses.

- Reconcile native Responses terminal events with the response body: an SSE event that disagrees with `response.status` is rejected in both streaming and non-streaming paths; failed terminals are rebuilt as a minimal error frame that never carries `response.output` tool calls. Argument delta/done and added-item snapshots must agree, and every argument-bearing frame is checked against `MaxArgumentBytes`.

### 中文

- 新增统一于 Chat Completions、Anthropic Messages 和 Responses 的供应商无关工具调用契约。工具声明、`tool_choice`、并行限制、参数解析、调用身份、终态和结束原因只校验一次，不再由各适配器各自实现。
- 在写出任何成功帧或缓冲的成功消息之前拒绝非法、截断或未声明的工具调用。参数只写了一半、`required`/`named`/`none` 选择未满足、缺少终止帧，都会变成结构化错误。
- 只有能兑现所选 choice、严格 schema 和 `parallel_tool_calls: false` 的供应商才会被普通路由和聚合路由选中，能力不足的成员在占槽之前即被跳过。
- 实时目录声明 `supports_tool_use: false` 的模型，即使所属供应商家族支持工具，也不会进入工具路由。
- 原生 Responses 的工具事件会缓冲到终态校验通过再下发，并校验每一批缓冲帧而不只是终态快照：已完成帧缺少参数时，即使终态补齐也会被拒绝；未完成回合绝不放出工具调用。
- 原生 Responses 在落盘前生成唯一不可变的交付计划，把流中可见调用和终态快照逐一对一：身份、工具类型、名称、完成参数、输出位置、`tool_choice`、并行限制、`required`/`named`/`none` 与调用上限全部对齐后才写出工具后缀；流中多调用、终态多调用、身份改写和严格 JSON 参数缺陷都会拒绝整段后缀。
- 非流式 Chat Completions 从 canonical 回合渲染，截断回合保留文本和 `finish_reason: length`，但不再暴露 `tool_calls`。
- 缓冲的 Chat 与原生 Responses 工具结果先校验再记录派发成功。假上游忽略 `tool_choice` 时返回 502 `invalid_upstream_tool_call` 并记为该次尝试失败，而不是 `ok`。
- 兼容 Messages 与 Responses 流最多写一次下游失败终态；转发层已经写出结构化错误时，handler 不再追加第二条。
- 非流式 Messages 与 Responses 的文本和工具项统一由 `RenderMessagesBlocks` / `RenderResponsesItems` 生成，成功响应来自 canonical 回合，而不是网关独立拼装。
- 修正供应商方言：WorkBuddy/Trae 的稳定调用 ID、Devin 原生 `tool_choice`、Qoder 错误帧与同帧文本、MiniMaxCode 按块索引绑定参数、Codex/Meta 失败与工具终态映射、Zhipu/Kimi/OpenCode 终止帧校验，以及 OpenCode 在三种协议下的 choice 映射。
- 原生 Responses 的 SSE 终态事件与响应体必须一致：`response.completed`/`response.incomplete` 与 `response.status` 冲突时，流式与非流式都拒绝；失败终态重建为最小错误帧，绝不再携带 `response.output` 中的工具调用。参数增量、`arguments.done` 与 `output_item` 快照必须一致，所有含参数的帧都会检查 `MaxArgumentBytes` 上限。
