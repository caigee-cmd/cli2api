### English

- The account state-event ledger no longer grows without bound. It has its own retention window (`CLI2API_STATE_EVENT_RETENTION_DAYS`, default 3 days) and a per-entity history cap (`CLI2API_STATE_EVENT_MAX_PER_ENTITY`, default 20), so a busy gateway can no longer outgrow a fixed age window. The newest event per account is always kept.
- Set `CLI2API_MANAGED_UPDATE=off` to run without the managed updater. The gateway now starts and serves traffic normally when no updater is installed, instead of blocking every request in maintenance while it retries an unreachable updater socket.
- A custom OpenAI-compatible endpoint now passes through the context window and token limits its own `/models` response declares, so clients size their context from declared data instead of assuming a window the endpoint never published. Endpoints that declare nothing are still left undeclared.

### 中文

- 账号状态事件账本不再无限增长。它有独立的保留期（`CLI2API_STATE_EVENT_RETENTION_DAYS`，默认 3 天）和每个实体的历史上限（`CLI2API_STATE_EVENT_MAX_PER_ENTITY`，默认 20），高负载网关不会再撑破固定的按时间窗口。每个账号的最新一条事件始终保留。
- 设置 `CLI2API_MANAGED_UPDATE=off` 可在不安装托管更新器的情况下运行。没有更新器时网关会正常启动并提供服务，不再因为一直重试连不上的更新器 socket 而把所有请求挡在维护模式。
- 自定义 OpenAI 兼容端点现在会透传它自己 `/models` 响应里声明的上下文窗口和 token 上限，客户端可以按声明数据估算上下文，而不再假设一个端点从未公布过的窗口。没有声明的端点仍然保持未声明。
