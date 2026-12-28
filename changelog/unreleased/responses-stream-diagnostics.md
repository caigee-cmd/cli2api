### English

- Show how much data a Responses stream received, whether it contained model output, and which terminal signals came from the upstream and the gateway.
- Reduce JSON decoding work for long Chat Completions and Responses requests that identify the conversation in the request body.

### 中文

- Responses 流诊断记录收到的字节与事件、模型是否产生输出，以及上游和网关各自发送的终止信号。
- 减少 Chat Completions 和 Responses 长请求通过请求体识别会话时的 JSON 解析开销。
