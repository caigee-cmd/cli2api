### English

- `ObserveStreamFailure` now passes the request context into `requestContextDone` (previously `context.Background()` made that gate a no-op), so client cancel matching the request context cannot cool an account.

### 中文

- `ObserveStreamFailure` 将请求 context 传入 `requestContextDone`（此前误用 `context.Background()` 使该门槛失效），与请求 context 匹配的客户端取消不会再冷却账号。