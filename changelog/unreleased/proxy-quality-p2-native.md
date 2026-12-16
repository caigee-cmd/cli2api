### English

- Custom accounts on the Responses wire relay `/v1/responses` natively; WorkBuddy non-stream chat keeps the upstream JSON body.
- Personal OpenAI-compatible providers (Kimi, Zhipu, CodeArts, OpenCode, FreeMilk, QwenWork, Doubao Work) prefer native chat passthrough when the upstream speaks chat completions.
- MiniMax Code relays `/v1/messages` on the Anthropic wire without rebuilding through chat.

### 中文

- 配置为 Responses 协议的 custom 账号会原生转发 `/v1/responses`；WorkBuddy 非流式 chat 保留上游 JSON 原文。
- 个人 OpenAI 兼容供应商（Kimi、Zhipu、CodeArts、OpenCode、FreeMilk、QwenWork、豆包工作）在上游为 chat completions 时优先原生透传。
- MiniMax Code 在 Anthropic 线路上原生转发 `/v1/messages`，不再经 chat 重建。
