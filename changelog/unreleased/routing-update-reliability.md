### English

- Keep the legacy check-ins URL routed to the console so it can redirect to the accounts page.
- Stop non-stream requests at the route wall-clock deadline without cooling the account when the provider attempt is still in flight.
- Preserve valid slash-named aggregate models and their configured native Responses attempt limits.
- Keep explicitly declared `auto` models in account catalogs while excluding display-name-only aliases.
- Preserve SSE message heartbeat frames during first-event error detection.
- Prevent an older positive quota probe from clearing a newer quota cooldown.
- Verify readiness and the expected version after a managed update recreates the application.
- Let restricted `auto` routes use confirmed-free enabled members when paid quota floors or cooldowns block paid members.

### 中文

- 保留旧签到地址的控制台路由，使其可以重定向到账号页面。
- 非流式请求达到路由总时限后终止在途尝试，且不因此冷却账号。
- 保留合法的斜杠逻辑模型 ID，并遵守原生 Responses 聚合的尝试次数限制。
- 仅保留目录明确声明的 `auto` 模型，不将显示名称误作模型别名。
- 首事件错误探测保留 SSE message heartbeat。
- 较早启动的正向额度探测不会清除随后写入的额度冷却。
- 托管更新重建应用后核验就绪状态和目标版本。
- 付费额度下限或冷却阻挡付费成员时，受限 `auto` 仅尝试已启用且确认免费的成员。
