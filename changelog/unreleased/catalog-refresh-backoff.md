### English

- Automatic catalog refreshes now honor each account's failure backoff, so a temporarily closed upstream group is no longer retried by every periodic poll or inflated into repeated consecutive failures.
- Startup no longer launches two independent catalog refresh passes, and provider error messages are surfaced without a duplicated JSON envelope.

### 中文

- 自动目录刷新现在遵守每个账号的失败退避，不再被周期刷新绕过，也不会把一次上游分组关闭累计成多次连续失败。
- 启动阶段不再重复触发两轮目录刷新；供应商错误会直接展示可读消息，不再重复嵌套 JSON 信封。