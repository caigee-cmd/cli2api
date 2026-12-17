### English

- Reliability routing now separates Retry / Cool / account-vs-model scope: peer hops use a per-kind budget, soft-open circuits are opt-in, and rate-limit cools stay model-scoped by default.
- System settings keep the global account routing strategy (including least-busy). Dispatch groups add a strategy-override switch: off inherits that global strategy for every aggregated model; on uses each group's saved strategy only for aggregated models.
- Aggregate strategy options align with the global router plus priority order, and PickRoute / seat ordering must follow the effective strategy strictly.

### 中文

- 可靠性调度拆成 Retry / Cool / 账号与模型作用域：同路由 peer 跳转按失败类型计预算，软熔断可按策略开启，默认限流冷却仍只落在模型级。
- 系统设置保留全局账号路由策略（含最少忙碌）。调度组新增策略覆盖开关：关闭时所有聚合模型跟随全局策略；开启后仅聚合模型使用各自保存的策略。
- 聚合策略选项与全局调度对齐并保留优先级顺序；选路与 seat 排序必须严格按生效策略执行。
