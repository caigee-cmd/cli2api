### English

- Give every adapter the canonical tool profile from `internal/toolcall`, so declared tools, tool choice and parallel calls reach the upstream payload unchanged.
- Replay a transient failure inside the adapter and report the internal retry count, keep an upstream `Retry-After` instead of a generic backoff, and stop a stream that ends without a terminal frame.

### 中文

- 各适配器统一使用 `internal/toolcall` 的规范工具档案，声明的工具、工具选择与并行调用原样进入上游请求体。
- 瞬时失败由适配器就地重放并回报内部重试次数，保留上游 `Retry-After` 而非通用退避，并对没有终态帧的流立即结束。
