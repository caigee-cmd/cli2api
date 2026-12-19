### English

- After an early-commit SSE heartbeat, Anthropic and Responses stream errors now close with message_stop / 
esponse.failed so clients do not hang waiting for a terminal frame (matching OpenAI [DONE]).

### 中文

- 早期提交 SSE heartbeat 之后，Anthropic 与 Responses 流式错误路径会分别补上 message_stop / 
esponse.failed 终止帧，避免客户端一直等待（与 OpenAI [DONE] 行为对齐）。
