### English

- All automatic startup catalog paths now share one effective probe per account and honor the failure backoff, instead of letting `RefreshAll` or lazy fills bypass it.
- Forced refreshes remain available for explicit operator and versionfeed actions.
- Unchanged temporary provider outages are logged at most hourly; the actionable `keeps failing` escalation is reserved for auth failures.

### 中文

- 启动阶段所有自动目录刷新路径现在按账号共享一次有效探测，并遵守失败退避，不再被 `RefreshAll` 或 lazy fill 绕过。
- 人工操作和版本通道切换仍可使用强制刷新。
- 未变化的临时供应商故障最多每小时记录一次；`keeps failing` 升级告警只保留给认证失效。