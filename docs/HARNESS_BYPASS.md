---
id: cli2api-harness-bypass
title: Harness bypass (direct upstream, no product CLI persona)
scope: [backend, ops]
status: canonical
read-when: verifying whether cli2api hits vendor upstream without product CLI/IDE system prompts
summary: Live and static evidence that this gateway can speak vendor cloud ports without re-injecting product CLI/IDE harness personas; downstream system prompts always pass through.
related: [docs/NATIVE_PROTOCOL_REQUESTS.md, docs/ARCHITECTURE_SUMMARY.md]
last-updated: 2026-12-18
---

# Harness bypass / 绕过产品 Harness 人设

## 目标（中文）

不是「变成官方公有 API」，而是：

- 各家 CLI/IDE（Codex、Qoder、Trae、WorkBuddy…）会在客户端塞超长 system / 身份句；
- 本网关已用同账号打**同一上游云端口**；
- 出站尽量只带**下游调用方**的内容，不要再叠一层产品默认人设。
- **永不剥离**下游 harness 的 system（`drop_system_prompt` 开关与代码路径已删除）。
- 请求里**本来就没有** system 时，仍走协议兜底（如 WorkBuddy 中性 leading system），避免上游硬拒。

## Goal (English)

Hit the **same vendor cloud port** the product harness uses, without re-injecting
that product's client-side system / identity prompt. Downstream harness system
prompts always pass through. The old `drop_system_prompt` switch and strip path
are removed. Protocol placeholders remain only when the client omitted system.

## Pass-through policy

- No console switch, no API field, no executor flag for stripping system prompts.
- SQLite may still have a legacy `accounts.drop_system_prompt` column (migration
  checksum frozen); the store always writes `0` and never exposes it.
- Empty-system clients still get protocol invents where required (WorkBuddy 11128,
  Command `""`).
- **Minimal keep for context / reasoning:** console no longer edits (or overlays)
  per-model context windows, Max mode, or reasoning defaults onto chat or the
  display catalog. `/v1/models` still advertises upstream capabilities;
  harness-sent levels still pass `ResolveReasoningLevel`; protocol invents stay.
  Model-pool capability fields remain catalog ads for virtual routes.

## Verdict legend

| Tag | Meaning |
|-----|---------|
| **live_pass** | 本机实机 A/B 通过 |
| **static_ok** | 无本机账号；代码/静态测试证明网关**不**注入产品人设 |
| **partial** | 可甩掉桌面超长人设，但仍有协议占位 / 上游会自注入 / 网关有编码前言 |
| **n/a** | 不适用（如 custom） |
| **live_skip** | 本机无凭证，未跑实机 |

## Full matrix（本机 2026-12-18）

| Provider | Live | Verdict | Conclusion |
|----------|------|---------|------------|
| **codex** | **pass** (`gpt-6-luna`) | **live_pass** | 省略/空 `instructions` → 200；自定义短 instructions 不自称 Codex CLI；故意贴 CLI 长文才会自称 |
| **qoder** | skip | **static_ok** | in-process COSY；不嵌 qodercli ~13k 人设 |
| **workbuddy** | skip | **partial** | 真实 system 不替换；缺 leading system 时补中性句（11128） |
| **trae** | skip | **static_ok** | Solo `llm_utils_chat` 无 IDE 人设 |
| **devin** | skip | **static_ok** | 无人设 invent |
| **command** | skip | **partial** | 有 system 透传；空 `""` 时上游可能塞 CLI 默认人设 |
| **zhipu** / **kimi** / **opencode** / **freemilk** / **codearts** / **kiro** / **meta** / **minimaxcode** / **qwenwork** / **deveco** | skip | **static_ok** | 透传；无人设 invent |
| **custom** | — | **n/a** | 运营自建上游 |

## Reproduce

```bash
go run ./scripts/harness-bypass-probe -provider=all -model gpt-6-luna

go test ./internal/executor ./internal/providers/openaicompat \
  ./internal/providers/codex ./internal/providers/workbuddy \
  -count=1 -run 'HarnessSystem|PrepareChatBody|EnsureLeadingSystem|BuildNativeBody'
```

## 硬限制

- 清不掉服务端审核 / 额度 / 账号策略
- WorkBuddy 零 system → 补中性占位（防 11128）
- Command 空 system → 上游可能自注入 CLI 默认人设

## Outbound field pass-through（CC Switch 主流 harness）

对齐对象：CC Switch 一线/二线客户端（Claude Code、Codex、OpenCode、Qoder CLI、
WorkBuddy、Kimi、MiniMax、Kiro、通用 OpenAI Chat 等）经本网关出站时，是否还吞
`tools` / `reasoning*` / 未知顶层字段。标签：

| Tag | Meaning |
|-----|---------|
| **PASS** | 首选 native/raw 路径上 tools + reasoning + 未知顶层大体存活 |
| **PARTIAL** | tools/reasoning 可用，但有规范化、形状改写或未知字段部分丢失 |
| **REBUILD** | 专有协议重建：未知顶层基本丢；tools/reasoning 需映射进私有 schema |
| **FORCE** | 协议必改/必 invent（空 system、max_tokens 等），与透传正交 |

### CC Switch 全量 harness → gateway

本网关只公开三口：`/v1/chat/completions`、`/v1/messages`、`/v1/responses`（加
`/v1/models`）。CC Switch 里带「路由」的项可把非原生方言转成这三口之一；带
「聚合」的项走本网关模型池/多供应商 failover。

| CC Switch harness | 典型方言 | 直连本网关 | 透传要点 | 缓存要点 |
|-------------------|----------|------------|----------|----------|
| **Claude Code** | Anthropic Messages | `/v1/messages` | native raw 保 `cache_control` / tools / 未知块 | sticky + Anthropic ephemeral |
| **Claude Desktop** | Messages（常经 CC「路由」） | `/v1/messages`（或路由后的 Chat） | 同 Claude Code；路由时以转换后 body 为准 | 同左；会话键勿漂 |
| **Codex** | OpenAI Responses | `/v1/responses` | Fields 拷贝；`prompt_cache_key` 透传/补 | sticky + `prompt_cache_key` |
| **Gemini CLI** | Gemini native | **暂不纳入**（本轮优化排除） | 需 CC Switch「路由」或后续立项 | — |
| **Grok Build** | Chat / Responses（按配置） | chat 或 responses | 走对应 native/compat | sticky；Responses 用 cache key |
| **OpenCode** | Chat / Messages / Responses | 三口皆可 | chat native PASS；跨方言 rebuild | sticky |
| **OpenClaw** | 同 OpenCode 族 | 三口皆可 | 同 OpenCode | sticky |
| **Hermes** | 多为 OpenAI Chat | `/v1/chat/completions` | openaicompat 保 tools/未知（剥网关键） | sticky |
| **Pi** / **Oh My Pi** | 多为 OpenAI Chat | `/v1/chat/completions` | 同上 | sticky |
| **MiniMax Code** | Anthropic Messages | `/v1/messages` | Messages native PASS | sticky + cache_control；`X-Mavis-Session-Id` 按账号+会话稳定派生 |
| **Kimi Code** | OpenAI Chat（`thinking`） | `/v1/chat/completions` | tools 保；effort→`thinking` | sticky |
| **DeepSeek Harness** | Chat / Messages（按配置） | chat 或 messages | 视入口；onlyReasoning 锁定档 | sticky |
| **Antigravity** | 多为 Chat 兼容 | `/v1/chat/completions` | openaicompat | sticky |
| **Copilot CLI** | OpenAI Chat | `/v1/chat/completions` | tools / tool_choice 保 | sticky |
| **WorkBuddy** | OpenAI Chat | `/v1/chat/completions` | map 保未知；零 system 补中性句 | sticky；`cache_retention` 可 opt-in；Anthropic 入站桥接补 `long` |
| **CodeBuddy CLI** | 同 WorkBuddy 族 | `/v1/chat/completions` | 同 WorkBuddy | 同 WorkBuddy |
| **ZCode** | 多为 Chat 兼容 | `/v1/chat/completions` | openaicompat | sticky |
| **Qoder CLI** | OpenAI Chat → COSY | `/v1/chat/completions` | REBUILD：未知顶层丢；tools/effort 映射 | sticky + 单 ephemeral `cache_control` |

### 缓存命中与路由（必须遵守）

1. **会话粘滞（sticky）**：同 `session` / conversation 键优先钉同一账号，前缀缓存才稳；401/429/5xx failover 才甩钉（见 `executor` sticky / `sticky_escape`）。
2. **按供应商缓存合约**（命中率先看单家，再谈整体）：
   - **Codex / Meta**：保留调用方 `prompt_cache_key`；缺省时用会话键派生（否则账号作用域），勿每请求 random。
   - **Anthropic 口**（Claude Code / MiniMax…）：透传 `cache_control`；勿在 native 路径经 ChatRequest 重建掉。MiniMax 另需稳定 `X-Mavis-Session-Id`（已按 conversation 派生，禁止每请求 random）。
   - **Qoder / QwenWork**：`session_id` 按账号+会话稳定派生（Qoder 另 `ensureCacheMarker` 恰一处 ephemeral）。
   - **WorkBuddy**：默认不 invent `cache_retention`；客户端 / `CLI2API_WORKBUDDY_CACHE_RETENTION` 显式优先；Claude Code 经 Anthropic 入站重建时桥接补 `long`。
   - **Meta Muse**：同 Codex，缺省补会话/`account` 作用域 `prompt_cache_key`。
   - **CodeArts**：`prompt_cache_key` / `chat_id` 优先按账号+会话派生；无会话时回退首条 user 文本哈希。
   - **Trae / DevEco**：`session_id`（及 DevEco `Session-Id`/`Chat-Id`）按账号+会话稳定派生；无会话才 one-shot。
   - **Command**：`x-session-id` 按账号+会话稳定派生；无会话才 one-shot。
   - **Kiro**：`kiro:conversation_id` 稳定；`agent_continuation_id` 每 turn 新发（turn 级，非 cache 键）。
3. **路由策略**：`PickRoute` + `SelectStateful`（PreferAccount / least_busy / WRR / priority 聚合等）权威；聚合池优先级与 sticky 冲突时以实现里的 preempt/escape 原因为准，不得为「省一次冷启动」绕过冷却/排除表。
4. **整体命中率**：建立在「单家合约正确 + sticky 稳定」之上；跨供应商 failover 必然冷缓存，属预期而非缺陷。

### Session / cache 键审计（2026-12-18）

| Provider | Cache / session 键 | 多轮稳定？ | 证据 |
|----------|-------------------|------------|------|
| **codex** / **meta** | `prompt_cache_key` | yes（conversation → account） | 静态测 + native 路径 |
| **minimaxcode** | `X-Mavis-Session-Id` | yes（account+conversation） | `sessionIDFor` 测 |
| **qoder** / **qwenwork** | `session_id` | yes | harness_bypass_static / sessionIDFor |
| **workbuddy** | `X-Conversation-ID` + 可选 `cache_retention` | yes；Anthropic→chat 桥 `long` | client_test / mapping |
| **trae** | `conversation_id`=`session_id` | yes（uid+session） | `conversationIDFor` |
| **deveco** | `Session-Id` / `Chat-Id` | yes；`x-deveco-task` 每 turn | headers.go |
| **codearts** | `prompt_cache_key`/`chat_id` | yes（conversation 优先） | `TestChatIDForPrefersConversation…` |
| **kiro** | `kiro:conversation_id` | yes；continuation 每 turn | payload.go |
| **command** | `x-session-id` | yes（account+conversation） | `sessionIDFor` |
| **zhipu** / **kimi** / **freemilk** / **opencode**(chat) / **custom** | 无独立 session mint；靠 sticky + body 前缀 | n/a | — |

### 验收清单（矩阵对照）

对每条「缓存要点」为 yes 的行，用下列门禁核对（Gemini CLI **本轮排除**）：

1. **Sticky**：同 conversation 键连续两轮 → 同一 `account_id`；制造 401/429 后才换号（`executor` sticky / `sticky_escape` 测）。
2. **Session 键不漂**：同账号+同 conversation 连续两轮 → 上表键值相等；不同账号不相等（各家 `*For` / harness_bypass_static）。
3. **Native 透传**：Claude Code → `/v1/messages` 保 `cache_control`；Codex → `/v1/responses` 保/补 `prompt_cache_key`；Chat 口 tools/未知顶层不因网关剥掉（openaicompat / native raw 测）。
4. **跨方言**：Anthropic→WorkBuddy 重建后仍有 `cache_retention=long`（或客户端显式值）；Anthropic→Chat 重建会丢 `cache_control`（`protocol_map` 已记录）；PreferNativeAnthropic 家（MiniMax / Anthropic-wire custom）走 raw 保断点；其它 Chat-only 家靠 sticky + 各自 session/`prompt_cache_key` 补车道，不假装恢复 Anthropic breakpoints。
5. **Catalog-only**：控制台不再 PATCH 出站 effort/context；`ResolveReasoningLevel` 仍 clamp 客户端档；`/v1/models` 仍广告能力。
6. **Persona**：出站不叠产品 CLI 长人设（HARNESS_BYPASS Full matrix + `go test …HarnessSystem|…`）。

### Provider matrix（registry 全量）

| Provider | Path | tools | reasoning | unknown top-level | Tag | Notes |
|----------|------|-------|-----------|-------------------|-----|-------|
| **codex** | Native Responses | keep（normalize shape） | clamp `reasoning.effort` | **keep**（Fields copy） | **PASS**+FORCE | ChatGPT 路径不 invent CLI instructions；`store`/session 等 upstream normalize |
| **meta** | Native Responses | keep | clamp effort | **keep** | **PASS** | 同 Responses Fields 路径 |
| **workbuddy** | Native Chat map | keep（choice 规范化） | client only（stored UI-only） | **keep**（map） | **PARTIAL**+FORCE | 零 system → 中性 leading；空/坏 tools 会删 |
| **trae** | Solo rebuild from map | keep（Solo 形） | client only（console max/effort UI-only） | **keep** on raw map | **PARTIAL** | PreferNativeChat=false；有 raw 走 ChatStreamRaw |
| **custom** / **zhipu** / **kimi** / **freemilk** / **codearts** / **opencode**(chat) | `openaicompat.PrepareChatBody` | keep | 各家字段（Kimi→`thinking`） | **keep** 减 gateway-only | **PASS** | 剥 `is_reasoning`/`context_length`/null 采样等网关键；CodeArts 另稳 `prompt_cache_key`/`chat_id` |
| **minimaxcode** | Native Anthropic raw | keep | thinking 随 Messages body | **keep**（Rewrite model/stream） | **PASS** | 原生 `/v1/messages` 最干净 |
| **qoder** | COSY rebuild | keep（`tools`/`tool_choice`） | `enable_thinking` + effort copy | **drop** | **REBUILD**+FORCE | invent `max_tokens` / `max_input_tokens` / `is_reasoning` |
| **qwenwork** | proprietary rebuild | mapped | `is_reasoning` 仅显式 | **drop**（raw 忽略） | **REBUILD** | ChatStreamRaw → ChatStream |
| **command** | private rebuild | flatten/normalize | effort string | **drop** | **REBUILD**+FORCE | 空 system → `""`；上游或自注入 CLI 人设 |
| **kiro** | private rebuild | OpenAI→Kiro tools；拒 Anthropic server tools | `reasoning` map | **drop** | **REBUILD** | nameless/choice 缺失则 omit |
| **devin** | Connect rebuild | alias/MCP strip fallback | 无 level | **drop** | **REBUILD**+PARTIAL | 否认时剥 MCP 形 tools，不 invent |
| **deveco** | Chat map | keep（forced 可 narrow） | effort 规范化 | **keep** 减 gateway-only | **PARTIAL** | GLM thinking 分流；与 openaicompat 同类剥键 |
| **opencode**(non-chat) | typed Anthropic/Responses builders | reshape | 随方言 | **drop** on typed | **PARTIAL** | Chat native PASS；跨方言走 payload 重建 |

### 读表要点

1. **一线最干净**：Codex/Meta（Responses native）、MiniMax（Messages native）、OpenAI-chat 兼容族（WB/custom/zhipu/kimi/… map/`PrepareChatBody`）。
2. **必丢未知顶层**：Qoder / QwenWork / Command / Kiro / Devin —— 专有口只能映射已知键。
3. **tools 风险点**：Devin（MCP 形态 fallback）、Trae/WB（坏 schema 整表删除）、Kiro（Anthropic server tools 直接拒）。
4. **reasoning**：一律走 `ResolveReasoningLevel`；WB/Trae **不**把控制台 stored/max 写进出站（catalog/UI only）。
5. **gateway-only 键**（`is_max_mode`、`context_length`、`reasoning_budget_tokens` 等）在 openaicompat/deveco 路径故意剥掉，不算 harness 吞字段。
