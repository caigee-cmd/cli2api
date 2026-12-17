### English

- Add **Adaptive** account routing (`adaptive`): scores recent errors, first-byte latency, and in-flight load, then weighted-random picks with a small exploration share so recovering accounts keep getting probed. Available as the global strategy and as a per-model aggregation strategy when override is on.

### 中文

- 新增**自适应**账号调度（`adaptive`）：按近期错误、首字节延迟与进行中负载打分，再加权随机选号，并保留少量探索流量以便恢复中的账号继续被探测。可作为全局策略，也可在开启策略覆盖时用于单个聚合模型。
