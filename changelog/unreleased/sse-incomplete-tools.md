### English

- OpenAI chat SSE: when upstream sends `finish_reason` without `[DONE]` and tool-call arguments are unfinished (would only normalize by inventing `{}`), the gateway now reports stream incomplete instead of synthesizing a fake `[DONE]`. Complete tool turns without `[DONE]` still salvage the terminal frame.
- Spec protocol matrix test: LoadBuiltins Specs are checked against the production RegisterProviders ID set and Spec-only shells (`openaicompat`).

### 中文

- OpenAI chat SSE：上游只给了 `finish_reason` 没有 `[DONE]`，且工具参数未完成（归一化只能凭空变成 `{}`）时，网关改为标记流不完整，不再伪造 `[DONE]`。参数完整的 tool_calls 仍会补终端帧。
- Spec 协议矩阵测试：对照生产 RegisterProviders ID 与仅 Spec 壳（`openaicompat`）校验 LoadBuiltins。
