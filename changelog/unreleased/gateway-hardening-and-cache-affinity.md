### English

- Preserve prompt-cache usage readings and stable OpenCode conversation sessions so cache-hit counts and account affinity survive long sessions.
- Add GET /ready (SQLite readiness plus draining state), keep GET /health liveness-only, and drain in-flight streams for CLI2API_SHUTDOWN_TIMEOUT (default 5m).
- Make inbound body limits (wire and decompressed) and shared egress keep-alive pool sizes configurable by environment; oversized requests now reliably return 413.
- Classify bare upstream 4xx responses as non-retryable invalid requests instead of cooling down accounts, and add X-CLI2API-Error-Source plus W3C trace propagation (X-Trace-Id / traceparent).
- Set the container timezone to Asia/Shanghai and document an SSE-safe Nginx reverse-proxy example.

### 中文

- 保留 prompt 缓存用量读数与稳定的 OpenCode 会话，让长会话中的缓存命中统计与账号粘性不丢失。
- 新增 GET /ready（检查 SQLite 与排空状态），GET /health 仅表示存活；SIGTERM 后按 CLI2API_SHUTDOWN_TIMEOUT（默认 5 分钟）排空在途流。
- 入站请求体限制（原始字节与解压后字节）和共享出站 keep-alive 连接池支持环境变量配置；超限请求稳定返回 413。
- 上游裸 4xx 归类为不可重试的无效请求，不再冷却账号；新增 X-CLI2API-Error-Source 与 W3C trace 贯穿（X-Trace-Id / traceparent）。
- 容器时区默认 Asia/Shanghai，并补充 SSE 安全的 Nginx 反向代理示例。