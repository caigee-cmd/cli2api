### English

- Preserve custom-relay catalog error envelopes and classify a temporarily closed account group as retryable provider unavailability, so cross-provider aggregates can fail over instead of stopping on a misleading JSON decode error.
- Log provider catalog failures with the upstream code and message instead of reporting them as decode failures.
- Coalesce concurrent catalog refreshes for the same account so startup triggers cannot count one upstream failure multiple times or immediately exhaust the retry budget.

### 中文

- 保留自定义中转目录错误信封，并将账号分组暂未开放归类为可重试的供应商不可用，跨供应商聚合会继续切换到其他成员，不再被误导性的 JSON 解码错误中断。
- 目录刷新失败时记录上游错误码和原始信息，不再错误标记为解码失败。
- 合并同一账号的并发目录刷新，启动阶段的多个触发源不会把一次上游失败重复计数或立即耗尽重试预算。
