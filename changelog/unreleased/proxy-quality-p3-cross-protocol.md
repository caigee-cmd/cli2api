### English

- Cross-protocol streams prefer a single hop: OpenAI chat SSE ↔ Anthropic Messages SSE convert directly (no ChatOutcome rebuild). Anthropic-dialect providers return Messages SSE unchanged when the client entry is `/v1/messages`.
- Remaining gaps still may go via OpenAI chat deltas: Anthropic client ← Responses upstream, Responses client ← Anthropic upstream, and Responses ↔ proprietary (COSY/Solo) beyond rebuild.

### 中文

- 跨协议流式优先单跳：OpenAI chat SSE ↔ Anthropic Messages SSE 直接转换（不再经 ChatOutcome 重建）。上游为 Anthropic 方言且客户端入口为 `/v1/messages` 时原样返回 Messages SSE。
- 仍可能经 OpenAI chat deltas 的缺口：Anthropic 客户端 ← Responses 上游、Responses 客户端 ← Anthropic 上游，以及 Responses ↔ 专有协议（COSY/Solo）在重建之外的路径。
