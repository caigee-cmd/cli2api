### English

- Preserve custom-relay catalog error envelopes and classify a temporarily closed account group as retryable provider unavailability, so cross-provider aggregates can fail over instead of stopping on a misleading JSON decode error.
- Log provider catalog failures with the upstream code and message instead of reporting them as decode failures.

### 中文

- 保留自定义中转目录错误信封，并将账号分组暂未开放归类为可重试的供应商不可用，跨供应商聚合会继续切换到其他成员，不再被误导性的 JSON 解码错误中断。
- 目录刷新失败时记录上游错误码和原始信息，不再错误标记为解码失败。
