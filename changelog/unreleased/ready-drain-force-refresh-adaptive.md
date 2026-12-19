### English

- CodeArts and MiniMax Code 401 retries reuse a peer-rotated credential instead of burning the single-use refresh token again.
- SIGTERM now waits `CLI2API_READY_DRAIN_DELAY` (default 12s) with `/ready=503` before shutting down so probes stop sending traffic.
- Adaptive routing ignores TTFB demotion until a seat has at least three latency samples, avoiding cold-start bias on small pools.

### 中文

- CodeArts 与 MiniMax Code 在 401 重试时会复用对端已轮转的凭证，避免再次消耗一次性 refresh token。
- SIGTERM 后会先以 `/ready=503` 等待 `CLI2API_READY_DRAIN_DELAY`（默认 12s）再关闭，让探针停止继续打量。
- Adaptive 路由在座位至少有 3 个时延样本后才做 TTFB 降权，减轻小账号池冷启动偏置。