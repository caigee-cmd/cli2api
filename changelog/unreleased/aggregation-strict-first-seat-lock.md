### English

- When failover is off for a dispatch group, routing now strictly locks to the first ordered canvas seat card (and its accounts) during selection; a later seat such as the custom-API seat is never reached, even when the first seat has no ready account. Previously the request-level attempt budget only capped retries after a send failure and did not stop cross-seat selection escape.
- The console editor now states the exact failover semantics (on = walk seats in canvas order and fail over; off = lock the first seat) and shows a prominent warning with a one-click enable action when the global per-model strategy override is off, because the saved Ordered strategy is then ignored in favor of the global routing strategy.
- The aggregation preview sends the live failover switch and attempt budget, reports the effective strategy and first-seat lock state, and marks later seats as locked instead of implying they are reachable.
- Compile-time seat groups are transient (`json:"-"`) and are not persisted; legacy member lists without a canvas document keep their previous routing behavior.

### 中文

- 调度组关闭故障转移时，选路阶段现在严格锁定画布排序后的第一个座位卡片（及其账号）；即使首座没有就绪账号，也不会逃逸到后面的座位（例如自定义 API 座位）。此前请求级尝试次数只限制请求发出失败后的重试，管不住选路期的跨座位跳转。
- 控制台编辑器现在明确说明故障转移的确切语义（开启＝按画布顺序跨座位兜底；关闭＝锁定首座），并在全局「按模型覆盖策略」关闭时显示醒目警告与一键开启按钮——因为此时保存的「有序」会被忽略，实际跟随全局路由策略。
- 调度组预览会携带当前故障转移开关与尝试次数，返回实际生效策略与首座锁定状态，并把后续座位标记为已锁定，而不是暗示它们仍可被尝试。
- 编译期座位分组为瞬态字段（`json:"-"`），不写入数据库；没有画布文档的旧版成员列表保持原有路由行为。
