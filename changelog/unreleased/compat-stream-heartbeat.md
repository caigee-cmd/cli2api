### English

- `/v1/messages` and `/v1/responses` streaming now use the same early-commit SSE heartbeat as `/v1/chat/completions`, so slow upstream heads no longer sit silent under proxy/client idle timeouts.

### 中文

- `/v1/messages` 与 `/v1/responses` 流式路径现与 `/v1/chat/completions` 一样使用早期提交的 SSE heartbeat，避免上游首字节过慢时被代理/客户端空闲超时掐断。