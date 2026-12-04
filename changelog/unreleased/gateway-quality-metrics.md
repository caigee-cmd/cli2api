### English

- Add a dedicated gateway quality model that separates TTFT, head wait, end-to-end latency, full/decode output throughput, and TPOT instead of conflating them in one latency number.
- Derive a delivery completeness verdict from upstream and downstream terminal facts, keeping client cancellations distinct from truncated or lost deliveries.
- Extend request statistics with TTFT P50/P95, an incompletion/delivery-loss rate, and average output throughput, all computed from persisted terminal facts.
- Add a pure SLO gate evaluator over an in-memory outcome sample; breaker and cooldown policy remains owned by the executor.

### 中文

- 新增独立的网关质量模型，把 TTFT、首字节等待、端到端延迟、全量/解码输出吞吐与 TPOT 分开定义，不再混在单一延迟数值里。
- 基于上、下游终态事实推导交付完整性判定，把客户端主动断开与截断、丢失的交付区分开。
- 请求统计补充 TTFT P50/P95、不完整/交付丢失率与平均输出吞吐，均由已落库的终态事实计算。
- 新增基于内存样本的纯函数 SLO 门控评估器；熔断与冷却策略仍由 executor 负责。
