### English

- Request-log windows now range-seek the `(created_at, id)` index instead of `substr()`-scanning every row; account provider/region resolves with one join per query instead of a correlated subquery per row; account model routing loads in two queries instead of one per account; and three unused request-log indexes were dropped to cut write cost.
- Console reliability changes now reach live traffic: the retry budget and failover wall clock are shared with the serving handler instead of only updating the console snapshot. Console-key rotation reloads workers before persisting, so a failed reload can no longer lock the operator out.
- Requests rejected at the API-key concurrency cap are recorded as errors instead of leaving permanent `started` rows; `/ready` no longer returns raw dependency error text; the boot log prints only a key prefix.
- Qoder request signing hashes the body in place instead of copying the whole payload twice per attempt.
- Console tabs use the documented accent-soft selection instead of a white indicator pill, and the account list ignores stale reload responses.

### 中文

- 请求日志的时间窗口改为直接走 `(created_at, id)` 索引，不再用 `substr()` 全表扫描；账号的 provider/region 由每行相关子查询改为每条查询一次 JOIN；账号可用模型改为两条查询而不是每个账号一条；并删除三个不再被读取的请求日志索引以降低写入开销。
- 控制台的可靠性设置现在真正作用到线上流量：重试预算与故障切换总时长与服务端共享，而不是只刷新控制台展示。控制台密钥轮换改为先重载 worker 再落库，重载失败不会再把人锁在门外。
- 在 API Key 并发上限处被拒绝的请求会记录为错误，不再留下永久的 `started` 行；`/ready` 不再返回原始依赖错误文本；启动日志只打印密钥前缀。
- Qoder 请求签名改为原地哈希请求体，不再每次尝试复制两遍整个负载。
- 控制台标签页改用设计规范要求的 accent-soft 选中样式，不再是白色浮层指示块；账号列表会忽略过期的刷新响应。
