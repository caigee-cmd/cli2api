### English

- Treat Anthropic and Responses streams that close before their terminal event as interrupted upstream streams. The gateway no longer emits a successful Chat completion terminator for a truncated cross-protocol response.

### 中文

- Anthropic 和 Responses 在正式终止事件前断开时会被识别为上游流中断。网关不会再为被截断的跨协议响应生成成功的 Chat 完成终止帧。
