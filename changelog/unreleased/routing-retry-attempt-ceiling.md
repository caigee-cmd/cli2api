### English

- Codex requests present the official stable CLI identity, `codex_cli_rs/0.179.0`.
- Preserve prompt-cache usage readings and stable OpenCode conversation sessions so cache-hit counts and account affinity survive long sessions.
- Add GET /ready (SQLite readiness plus draining state), keep GET /health liveness-only, and drain in-flight streams for CLI2API_SHUTDOWN_TIMEOUT (default 5m).
- Make inbound body limits (wire and decompressed) and shared egress keep-alive pool sizes configurable by environment; oversized requests now reliably return 413.
- Classify bare upstream 4xx responses as non-retryable invalid requests instead of cooling down accounts, and add X-CLI2API-Error-Source plus W3C trace propagation (X-Trace-Id / traceparent).
- Set the container timezone to Asia/Shanghai and document an SSE-safe Nginx reverse-proxy example.
- Harden client-supplied remote image fetching (CodeArts inlining): only public addresses are dialed, every redirect hop and resolved IP is validated (DNS rebinding is checked at dial time), and non-image responses are rejected; set `CLI2API_IMAGE_FETCH_ALLOW_PRIVATE=1` for LAN/loopback attachment hosts.
- Bound custom usage scripts further: oversized usage responses are rejected instead of truncated, and the goja runtime now caps call-stack depth alongside the existing timeout interrupt.
- Enforce the 256-account per-request ceiling for exhaustive failover and aggregated priority routes, so an oversized pool can never turn one request into an unbounded account walk.

### 中文

- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.179.0`。
- 保留 prompt 缓存用量读数与稳定的 OpenCode 会话，让长会话中的缓存命中统计与账号粘性不丢失。
- 新增 GET /ready（检查 SQLite 与排空状态），GET /health 仅表示存活；SIGTERM 后按 CLI2API_SHUTDOWN_TIMEOUT（默认 5 分钟）排空在途流。
- 入站请求体限制（原始字节与解压后字节）和共享出站 keep-alive 连接池支持环境变量配置；超限请求稳定返回 413。
- 上游裸 4xx 归类为不可重试的无效请求，不再冷却账号；新增 X-CLI2API-Error-Source 与 W3C trace 贯穿（X-Trace-Id / traceparent）。
- 容器时区默认 Asia/Shanghai，并补充 SSE 安全的 Nginx 反向代理示例。
- 加固客户端提交的远程图片抓取（CodeArts 内联）：仅允许拨号公网地址，逐跳校验重定向与解析出的所有 IP（拨号时再次校验以防 DNS rebinding），并拒绝非图片响应；如需访问局域网/回环附件主机可设置 `CLI2API_IMAGE_FETCH_ALLOW_PRIVATE=1`。
- 进一步约束自定义用量脚本：超限的用量响应直接拒绝而非截断，goja 运行时在既有超时中断之外新增调用栈深度上限。
- 普通路由与聚合优先级路由的单请求穷举重试统一封顶 256 个账号，账号池再大也不会让一次请求无界遍历全部账号。