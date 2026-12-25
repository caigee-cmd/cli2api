### English

- Route custom accounts through the translated chat path when the account credential speaks OpenAI instead of sending `/v1/messages` and `/v1/responses` into a native bridge that can only return 400; Anthropic- and Responses-protocol custom accounts keep their native passthrough.
- Release the account concurrency slot when a Gemini stream aborts after the SSE headers were already committed, and make the stream heartbeat handoff atomic so a keepalive timer cannot take over the writer mid-handoff.
- Keep two distinct tool calls apart when an OpenAI-compatible upstream reuses a non-zero tool-call index in an Anthropic-compatible stream.
- Stop `/api/logs/usage` from pre-allocating a Series slice sized by the requested window in hours.
- Reject non-POST calls to the update prepare/apply endpoints and non-GET calls to the console models list; account `rewarm` and `login/pat` actions now require POST.
- Estimate streamed worker completion tokens from the generated text and decode non-stream worker bodies with a streaming UTF-8 decoder.

### 中文

- custom 账号凭据为 OpenAI 协议时，`/v1/messages` 与 `/v1/responses` 改走翻译后的 chat 路径，不再进入必然返回 400 的原生桥接；Anthropic / Responses 协议的 custom 账号仍保留原生透传。
- Gemini 流式在已提交 SSE 响应头后中止时会归还账号并发槽位；流式心跳交接改为原子操作，保活定时器不会再在交接过程中抢占 writer。
- OpenAI 兼容上游在 Anthropic 兼容流中复用非零 tool-call index 时，两个不同的工具调用不再被合并。
- `/api/logs/usage` 不再按请求窗口的小时数预分配 Series 切片。
- 更新 prepare/apply 接口仅接受 POST，控制台模型列表仅接受 GET/HEAD；账号 `rewarm` 与 `login/pat` 操作要求 POST。
- worker 流式完成 token 估算改为基于实际生成文本，非流式响应体使用流式 UTF-8 解码器。