### English

- Clamp restored rate-limit cooldowns to the 10-minute maximum so a pre-upgrade over-long deadline cannot keep an account parked for hours.
- Reconcile request rows left open by a previous process at startup, marking them terminal with `gateway_restart` instead of leaving stale `streaming`/`started` rows.
- Record `upstream` on streamed request usage from real upstream usage frames while keeping locally estimated usage sourceless.
- Mark terminal failed attempts as `error` in attempt history instead of `failover`, and record client-canceled attempts with `error_kind=canceled`.
- Back off automatic catalog refresh retries after failures and throttle identical failure logs while keeping the last error visible.

### 中文

- 启动恢复限流冷却时将其限制在 10 分钟上限内，避免升级前遗留的超长截止时间让账号长时间停用。
- 启动时把上一进程遗留的未结束请求行标记为终态并写入 `gateway_restart`，不再保留过期的 `streaming`/`started` 行。
- 流式请求日志根据真实上游用量帧记录 `upstream`，同时保持本地估算用量不虚构来源。
- 尝试历史中把最终失败的尝试标记为 `error` 而非 `failover`，并为客户端取消的尝试记录 `error_kind=canceled`。
- 目录自动刷新失败后按退避间隔重试，并抑制重复的相同错误日志，同时保留最近一次错误信息可见。
