### English

- Conversation repair now runs at a single point before provider selection, so incomplete tool rounds, orphan tool results and empty assistant turns cannot reach any upstream and trigger a 400.
- Native raw OpenAI and Anthropic relays apply the same repair and sanitization as the translated paths; gateway-only tool fields can no longer leak upstream and malformed raw bodies fail locally instead of at the provider.
- Anthropic requests with a leading assistant turn get a synthetic user turn; requests that normalize to no messages are rejected before they reach the provider.
- A stream that ends with a finish reason but without a `[DONE]` sentinel is treated as complete, while a stream with neither is still reported as truncated.
- Tool declarations and historical tool calls now share one portable name map, including replayed calls whose declaration is no longer in the request, so a resumed agent session cannot reintroduce a dotted or slashed name the upstream rejects.
- Added conversion, stream and raw-body matrix tests plus fuzzing for Anthropic blocks, OpenAI/Responses input, all three upstream builders, native SSE relays and both raw rewrites.

### 中文

- 会话修复现在收敛到供应商选择之前的单一入口，不完整的工具轮、孤儿 tool_result 和空的 assistant 轮不会再进入上游并触发 400。
- 原生 OpenAI / Anthropic 直通与翻译路径使用同一套修复和清洗；网关内部工具字段不会再泄漏到上游，非法 raw body 在本地直接失败，而不是到供应商才报错。
- 首条为 assistant 的 Anthropic 请求会补一条合成 user 轮；归一化后没有任何消息的请求会在到达供应商前被拒绝。
- 收到 finish_reason 但没有 `[DONE]` 的流按完整处理；两者都没有时仍然判定为截断。
- 工具声明和历史工具调用现在共用同一张可移植名称映射；即使请求里已经没有对应的工具声明，重放的旧调用也会被清洗，恢复的 agent 会话不会再带回上游拒绝的点号或斜杠名称。
- 新增 Anthropic 内容块、OpenAI/Responses 输入、三种上游 body、原生 SSE 转发和两种 raw 重写的矩阵测试与模糊测试。
