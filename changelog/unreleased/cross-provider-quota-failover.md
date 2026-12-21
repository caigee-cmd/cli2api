### English

- Cross-provider aggregated models now fail over to the next provider when an upstream stream reports quota exhaustion, including Trae Solo code 4008.
- Sticky aggregate routing can escape a quota-exhausted provider when another member has a ready account.
- FEFO keeps the v0.8.19 behavior that uses provider-reported quota window reset times to break ties when balances are known and equal.

### 中文

- 跨供应商聚合模型在上游流式响应报告额度耗尽时会继续切换到下一个供应商，包括 Trae Solo 4008。
- 当其他成员仍有可用账号时，粘性聚合路由不会再被额度耗尽的供应商锁住。
- FEFO 保留 v0.8.19 的行为：余额已知且相等时，使用 Provider 上报的配额窗口重置时间打破平局。
