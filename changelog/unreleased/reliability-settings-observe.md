### English

- System settings now expose **soft-open circuit**, **peer-hop retry budgets**, and the **wall-clock failover cap**, persisted as `reliability_settings` and applied on boot / PATCH.
- Routing tab shows live **adaptive EMA samples** and soft-open counters (`routing_health`) so operators can see which seats the adaptive scorer is learning.

### 中文

- 系统设置现可调节 **soft-open 熔断**、**换号预算**与**墙钟故障转移上限**，持久化为 `reliability_settings`，启动与 PATCH 时生效。
- 路由页展示实时 **自适应 EMA 样本**与 soft-open 计数（`routing_health`），便于观察自适应打分在学哪些座位。
