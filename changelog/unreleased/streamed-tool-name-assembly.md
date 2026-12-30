### English

- Streamed tool names now remain complete across incremental and cumulative SSE events, including continuation frames that omit a call ID while retaining the tool-call index. Distinct calls remain separate when an upstream omits both index and call ID.

### 中文

- 工具名以增量或累计片段发送、后续帧省略调用 ID 但保留工具调用索引时，Chat Completions、Messages 和 Responses 客户端现在仍会收到完整名称。上游同时省略索引和调用 ID 时，不同工具调用仍会分开传递。
