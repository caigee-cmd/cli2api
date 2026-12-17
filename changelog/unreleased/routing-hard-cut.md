### English

- Hard-cut account routing to four global strategies: balanced (`weighted-round-robin`), least-busy, primary (`fill-first`), and FEFO. Aggregation models keep ordered (`priority`) as a fifth option when strategy override is on.
- Removed `least-quota-first` and `most-quota-first`. On boot, stored global and aggregation values migrate to FEFO; `round-robin` migrates to balanced. PATCH rejects the old names.
- Console copy separates account **weight** from member **order**, so primary/balanced are no longer described as “priority” in the confusing sense.

### 中文

- 账号调度硬切为四种全局策略：均衡（`weighted-round-robin`）、最少忙碌、主号优先（`fill-first`）、FEFO。调度组在开启策略覆盖时可另选有序（`priority`）。
- 删除 `least-quota-first` / `most-quota-first`。启动时全局与聚合存量值迁到 FEFO；`round-robin` 迁到均衡。PATCH 拒绝旧名。
- 控制台文案区分账号**权重**与成员**顺序**，避免把主号优先/均衡误说成「优先级」。
