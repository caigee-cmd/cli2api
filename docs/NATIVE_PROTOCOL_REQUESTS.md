---
id: cli2api-native-protocol-requests
title: 原生协议请求的现状与后续
scope: [gateway, executor, translate, providers]
status: current
read-when: 理解三个公共入口与上游协议的关系、改 Responses 原生链路或评估 ChatRequest 边界时
summary: 三个公共入口的当前转发方式。Responses 在 adapter 声明原生能力时保留原文；Chat 与 Messages 在 adapter 声明 Chat/Messages 原生能力时保留原文，否则先译成 ChatRequest。Codex 两条路径共用同一套上游约束。
related: [AGENTS.md, docs/ARCHITECTURE_SUMMARY.md, docs/REFACTORING.md, docs/DEVELOPMENT.md]
last-updated: 2026-12-26
---

# 原生协议请求的现状与后续

## 1. 现在是什么

第一轮已经落地。Chat 与 Messages 的原生入口也已由 adapter 能力接口接通；没有原生能力的账号仍走兼容翻译，且翻译层持续补齐 Claude/OpenAI 的块级差异。本文描述当前代码，不是待实施设计。

- `translate.ChatRequest` 仍是兼容表示，不再是所有请求的强制中间表示。
- 客户端入口决定返回协议，adapter 决定怎么访问上游。两边互不绑定。
- 每个 adapter 声明 `UpstreamDialect`（`openai_chat` / `anthropic_messages` / `openai_responses` / `cosy` / `solo` / `private`）和可选 `NativeEntries`。Executor 用 `PreferNativeChat` / `PreferNativeAnthropic` / `PreferNativeResponses` 决定同方言透传；专有方言（COSY/Solo/private）走重建，其中声明了 `NativeChat` 的 Trae Solo / DevEco 会从原始 JSON map 重建（raw-ish）。
- `/v1/responses` 先保留原文。可翻译的请求按 `PrefersNativeResponses` 提示优先尝试 `NativeResponsesStreamer`；选中账号没有原生能力或返回 `ErrUnsupported` 时，在同一账号上回退 chat 链路，不因原生能力过滤候选。不可翻译的请求走 strict native 路径，只选有原生能力的进程内账号，找不到则返回 400 `unsupported_request`。
- `/v1/chat/completions` 与 `/v1/messages` 优先走 `NativeChat` / `NativeAnthropic`。同方言且声明了对应 Native 时，`ErrUnsupported` 对非 custom 账号视为硬失败，不再 silent 回退 ChatRequest；custom 因多协议仍可回退。专有方言 raw-ish 路径和缺失 raw body 时仍走兼容路径。
- 路由、权限、冷却、重试和日志仍在 executor。没有第二套直通执行器。
- 原生能力看接口与方言，不看 provider 名字。gateway 里没有 `if provider == "codex"`。

「原生」指不经 Chat 重建，从而保住 item 顺序、id、`call_id`、namespace 和未知成员。它不是 HTTP body 的字节级复制。Codex 上游不接受的字段会按明确清单改写，见第 4 节。

## 2. 三个入口现在怎么转发

```text
/v1/messages            Messages ──→ 有 NativeAnthropic？ ──是──→ 原文/重放 ─┐
                          └─否──→ ChatRequest ──────────────────────────────┤
/v1/chat/completions    Chat ─────→ 有 NativeChat？ ──是──→ 原文/raw-ish ───┤
                          └─否──→ ChatRequest ──────────────────────────────┼─→ 选号
/v1/responses           保留原文 ──→ 有 NativeResponses？ ──是──→ 原文副本 ──┤
                          └─否且可转 Chat──→ ChatRequest ─────────────────────┘
                                                    │
                         选中的 adapter 决定上游协议
                         Codex：两条路径都打 Responses，并套同一套上游约束
                         其他：沿用各自的 Chat / 私有协议
                                                    │
                         返回格式仍由入口决定
                         Responses 原生结果：SSE 转发，或从终态事件收完整 JSON
                         其他：先回到内部兼容结果，再编码成入口协议
```

### 2.1 `/v1/responses`

`HandleResponses` 有上限地读完 body，解析为 `translate.NativeResponsesRequest`。非法 JSON、非对象、尾随值、缺 `model` 或 `input` 直接拒绝。配置外部主密钥与加密 `ResponseStateStore` 后，`previous_response_id` 或 `conversation` 会从网关侧状态库读取历史并物化进 `input`（二者不可同时使用；无状态存储时 `previous_response_id` 返回 `unsupported_capability`）；原生上游收到的请求已移除这两个网关自管字段。

兼容转换 `Compat()` 会试一次，但失败不再挡住请求。随后：

1. 原文可翻译成 `ChatRequest` 时，路由候选不按原生能力过滤；网关用 `PrefersNativeResponses` 作为非流式提示。executor 对选中的账号尝试 `NativeResponsesStreamer`：每次尝试从原文取一份副本，带上 `providers.RequestOptions`（目前只有本次上游模型 id，system 永透传）。流式转发上游 SSE；`stream:false` 仍向上游要 SSE，再由 `translate.CollectResponses` 取出终态 `response` 对象。
   - **流式**：该账号没有 `NativeResponses` 或返回 `ErrUnsupported` 时，在同一次尝试里回退到该账号的 chat 链路；其他上游错误不降级。
   - **非流式**：该账号没有 `NativeResponses`，或 adapter 对本次请求返回 `ErrUnsupported` 时，executor 在任何上游调用之前返回 `ErrUnsupported`，由网关改走 `ChatNonStream`。非流式路径不会先发一条 chat 流再丢弃，因此一次请求只产生一次上游生成，也不会把会话绑定到一个没有真正服务的账号上。
2. 原文不能翻译成 `ChatRequest` 时，网关要求 strict native 路径（`HasNativeResponsesRoute` 先确认有路由）：executor 只把有 `NativeResponses` 的进程内账号作为候选；没有原生候选时返回 `unsupported_request`，不会改走有损的 Chat 重建。
3. 原生流式失败且已经开始向客户端写响应后，不再换号重放。

Codex、Meta 和 Custom（仅 responses 协议账号）实现了 `NativeResponsesStreamer`。

### 2.2 `/v1/chat/completions` 和 `/v1/messages`

两条入口先尝试原生能力，再回退到兼容翻译。

- `Chat` 入口在 adapter 的方言与 `NativeEntries` 允许 `NativeChatStreamer` 时把原始 body 交给 `ChatStreamRaw`。OpenAI chat 方言的 WorkBuddy、Zhipu、Kimi、FreeMilk、CodeArts、OpenCode、QwenWork 和 Custom 都声明了该能力（CodeArts/Custom 另有 `NativeChatNonStreamer`）；QwenWork 的 `ChatStreamRaw` 内部仍调用 `ChatStream` 重建，不做原文透传。Trae Solo 与 DevEco 属于专有方言 raw-ish 重建：executor 在原始 body 存在时调用 `ChatStreamRaw`，`ErrUnsupported` 回退到 `ChatRequest`。PreferNativeChat 的非 custom 账号返回 `ErrUnsupported` 是硬失败；Custom 回退到 `ChatRequest`。
- `Messages` 入口在 adapter 实现 `NativeAnthropicStreamer` / `NativeAnthropicNonStreamer` 时把原始 Messages body 交给 `MessagesStreamRaw` / `MessagesNonStreamRaw`；MiniMax Code（Anthropic 方言）与 Custom（Anthropic 协议账号）已接入。PreferNativeAnthropic 的非 custom 账号返回 `ErrUnsupported` 是硬失败；Custom 回退到 `ChatRequest`。
- 没有原生能力的账号仍使用 `TranslateAnthropicMessages` 把 Messages 变成 `ChatRequest`。选中 Codex 时，`buildBody` 再把消息建成 Responses `input`，进入第 4 节的上游改写。
- 翻译层对 Claude 文档块、服务端工具块、tool_result 名称、空工具结果、`top_k`、`thinking` 和 OpenAI `file` / Responses `input_file` 做显式映射；未知的新块类型降级为文本标记，不让单个块拒绝整个请求。

非流式的兼容结果仍是 `ChatOutcome`。这只发生在没有原生能力的路径，以及回退后的 Chat/Messages 入口。

## 3. 请求和能力现在落在哪

| 内容 | 现在的位置 | 约束 |
| --- | --- | --- |
| Responses 原文 | `translate.NativeResponsesRequest` | 自有 body。`Fields()` 每次返回副本，failover 不能改到下一次 |
| 兼容表示 | `translate.ChatRequest` | Chat/Messages 的唯一内容；Responses 仅在原生尝试不可用/返回 `ErrUnsupported` 且转换成功时使用 |
| 本次执行决定 | `providers.RequestOptions` | 显式参数，不放进 context。目前是上游模型 id（system 永透传） |
| 原生能力 | `NativeResponsesStreamer` / `NativeChatStreamer` / `NativeAnthropicStreamer`（及非流式变体） | 入参是原文（或原文指针）和 `RequestOptions`；能力由接口与方言共同决定 |
| 事件判定 | `translate.ParseResponsesEvent` | relay 和 collector 共用。`response.failed` 是终态错误，不再补第二条错误帧 |
| 工具名还原 | `execution.ResponseToolNames` | 只在 gateway。兼容转换失败时从原文的 tools 声明补 |

`ProviderChat` 的 `ChatRequest` 签名没改。`context` 仍只带取消、超时和请求追踪，不带请求主体。

选号、权限、pin、粘性和日志仍在 `executor.Prepare` 和原来的尝试循环里。原生请求的 reasoning 取 `reasoning.effort`。会话种子优先用显式 header，其次用兼容转换算出的内容种子；只有兼容转换给不出种子时，才用原文里稳定的首个 user item。追加后续 item 不改变这个种子。

日志不会为了凑 `MessageCount` 去转换原文。兼容转换失败时，消息条数就是 0，不把 Responses item 数假装成 chat message 数。

## 4. Codex 上游约束

ChatGPT Codex 后端不是公开 Responses API 的超集。CLIProxyAPI 在每次 `/responses` 调用前做同一组改写；本仓库两条路径共用 `normalizeCodexUpstream`，所以原生转发和 Chat/Messages 翻译出去的形状一致。

这是明确清单，不是「未知字段一律保留」，也不是「未知字段一律删掉」。

| 字段 | 处理 |
| --- | --- |
| `model` | 换成这次尝试解析出的上游模型 |
| `stream` | 强制 `true`。客户端是否流式只决定 gateway 转发还是收集 |
| `store` | 强制 `false` |
| `include` | 保留客户端已有条目，缺少 `reasoning.encrypted_content` 时前置补上；缺失/不可解析时改成只含该项的数组 |
| `instructions` | 缺省或 JSON null：ChatGPT 凭证路径保持省略，非 ChatGPT Codex 后端补 `""`（协议要求）。ChatGPT 路径还会删除空字符串 instructions；非空 instructions 与 input 里的 system/developer 消息保留（`system` role 改成 `developer`） |
| `input` | 字符串收成一条 user message。`system` 改成 `developer`。剥掉 `prompt_cache_breakpoint`。item 顺序、`call_id`、namespace 和未改写的成员保留 |
| item `id` | 补 `msg_` / `rs_` / `fc_` / `ctc_` / `ctco_` 前缀；超过 64 字符的截断。超长且带 `encrypted_content` 的 reasoning item 丢掉，因为截断会破坏回放 |
| reasoning item | `content` 清空，空 summary 时先把 `reasoning_text` 提升进去。没有 `encrypted_content` 的 id 去掉，避免 `store:false` 被当成查找 |
| `reasoning.effort` | 按 catalog clamp。其他 reasoning 成员保留；lite 模型另把 `reasoning.context` 设为 `"all_turns"` |
| `parallel_tool_calls` | lite 模型强制 `false`；非 lite 保留客户端显式值（true/false），缺省不 invent；无工具（缺省/空数组）时非 lite 删除该字段 |
| `service_tier` | 只留 `priority` 和 `ultrafast`。`fast` 改成 `priority`，其他值删掉 |
| `tools` / `tool_choice` | `web_search_preview` / `web_search_preview_2025_03_11` 改成 `web_search`。schema 里去掉 `\p{}`、`\P{}`、`\0` 这类 pattern；足够大的纯常量 `oneOf` / `anyOf` 收成 `enum` |
| 后端直接拒绝的顶层字段 | 删掉 `max_output_tokens`、`max_completion_tokens`、`max_tokens`、`temperature`、`top_p`、`top_k`、`truncation`、`user`、`prompt_cache_options`、`prompt_cache_retention`、`safety_identifier`、`stream_options`、`previous_response_id`、`generate`、`context_management` |
| `prompt_cache_key` | 调用方的值优先；缺失/null 时填入 conversation 作用域（无会话则账号作用域）的 session id。非 ChatGPT Codex 后端请求头同时带 `Session-Id`；ChatGPT 凭证路径会删除 `prompt_cache_key`，并把 session id 置空（不发送 `session_id` / `X-Client-Request-Id` 请求头） |
| 其他未知成员 | 原样保留。保留不等于上游接受；上游拒绝会作为该次尝试的错误返回 |

非 ChatGPT Codex 后端的请求头另加 `X-Codex-Routing-Hint: model=<slug>`（保留的 `priority`/`ultrafast` 档位会追加 `;tier=<tier>`）；lite 模型再加 `X-OpenAI-Internal-Codex-Responses-Lite: true`。UA、`Originator` 和 `Chatgpt-Account-Id` 仍由 `SetChatHeaders` 设置；ChatGPT 凭证走 SIWC 路径，不发送上述 routing hint/lite 头，并额外删除 `prompt_cache_key`、`prompt_cache_retention`、`prompt_cache_options`、`max_output_tokens`、`max_completion_tokens`、`temperature`。

Chat/Messages 翻译路径还会先做消息到 item 的重建（tool 结果变成 `function_call_output`，函数工具从 Chat 嵌套形状展开）。那一步不是原生保真；上游约束是在重建之后才套上的。

## 5. 输出和失败

- 原生流式转发上游事件，不压成 chat delta。namespace 工具名在响应里还原。
- 原生非流式只取 `response.completed` 或 `response.incomplete` 上的完整 `response` 对象，不经 `ChatOutcome`。
- `response.failed` 记为错误。事件已经转给客户端时，不再追加第二条错误帧。
- strict native 路径的候选耗尽后不自动改走有损的 Chat 重建；没有原生候选且兼容转换也失败时，请求直接失败。可翻译的 preferred 路径在选中账号缺少原生能力或返回 `ErrUnsupported` 时才回退：流式在同一次尝试里回退到该账号的 chat 链路，非流式不发起上游调用，交给网关的 `ChatNonStream`。
- 协议不兼容不给账号加冷却。上游的限流、认证和可用性错误仍走原来的分类。
- 响应已经开始写给客户端之后不换上游再拼一段。
- 原文、加密内容和凭证不进默认日志。

fake 测试证明字段按上面的清单改写、其余成员留下来、失败终态不会被当成成功。它不证明某个真实 ChatGPT 账号接受全部保留字段，也不证明加密 reasoning 可以跨账号回放。

## 6. 后续

已落地（本轮）：OpenAI 兼容个人供应商 `NativeChat`（WorkBuddy、Zhipu、Kimi、FreeMilk、CodeArts、OpenCode、QwenWork、Custom）、Codex / Meta / Custom `NativeResponses`、MiniMax Code / Custom `NativeAnthropic`、OpenAI↔Anthropic 单跳、Trae / DevEco raw-ish 重建、Qoder stream salvage 收窄。

本轮已补齐（网关侧，模拟与单跳 bridge 测试覆盖）：

- Anthropic ↔ Responses 请求/响应与流式单跳转换（重要字段有损时返回 `unsupported_capability`）；当存在对应 native 路由时直接使用，不走 OpenAI Chat 双跳。请求无法无损转换到 Anthropic Messages 时不再整体拒绝：网关跳过 bridge，改由 native Responses 或 chat 路径处理，只有在没有任何其他路径可以服务时才返回 `unsupported_capability`。
- Responses → Anthropic 非流式 bridge 与其他非流式路径一样受路由总时限约束：预算耗尽时取消在途 attempt 并归类为 `route_deadline`，不给账号加冷却；流式 bridge 在预算耗尽后不再开始新的 attempt。
- `previous_response_id` 与网关侧 `conversation` 加密状态（按 API Key、session 和 response ID 隔离，带 TTL 与大小上限；无外部主密钥或存储不可用时 fail-closed）。

仍未做：

- Responses ↔ 专有上游（COSY / Solo / 私有协议）仍需专用 builder 保真边界核查；部分路径仍走显式转换。
- `/v1/embeddings` 与 Gemini `generateContent` 的网关入口与独立 IR 已落地，但当前生产 Provider 尚未声明 Embeddings / Gemini 槽位；对这些生产 Provider 调用会返回标准 501 `unsupported_capability`。
- 真实账号上的多轮验收。本地测试和这一步仍然分开记。

**边界：ChatRequest 是兼容路径，不是同方言透传的入口。原生协议是 adapter 显式实现的能力，并用 UpstreamDialect 约束。executor 仍是唯一的选号和执行策略中心。**
