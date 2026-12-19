### English

- Responses `response.failed` events and Anthropic error frames now classify through their nested error code/message (including rate-limit and invalid-request errors), and incomplete non-stream Responses streams no longer cool the account.
- Concurrent provider-settings saves preserve every provider entry, evicted models disappear from the projected display catalog immediately, and full-day weekday schedules report the next open at local midnight.
- Legacy Qoder worker admin/quota responses are bounded, and Qoder non-stream worker completions above 1 MiB are no longer truncated.

### 中文

- Responses 的 `response.failed` 事件与 Anthropic 错误帧现按嵌套的错误码/消息分类（含限流与无效请求错误），非流式 Responses 流不完整时也不会再冷却账号。
- 并发保存供应商设置不再丢失条目，被移除的模型会立即从展示目录投影中消失，整日可用且按星期限制的排程会把下次开放时间报告为本地零点。
- 旧版 Qoder worker 的管理/配额响应有大小上限，Qoder 非流式 worker 响应超过 1 MiB 时不再被截断。
