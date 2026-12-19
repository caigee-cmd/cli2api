### English

- Account list tests assert by id so same-second SQLite creates under WAL do not flake on `ORDER BY created_at, id`.
- Auth-like body classification matches `401`/`403` as tokens, not digit substrings inside request ids.
- `MarkClassified` no longer demotes adaptive seats on `KindInvalidRequest`.
- Stream heartbeat marks headers committed under the write lock immediately after Flush so failover cannot race flushed identity headers.

### 中文

- 账号列表测试按 id 断言，避免 WAL 下同秒创建在 `ORDER BY created_at, id` 上偶发错序。
- Auth 类错误正文仅把 `401`/`403` 当作独立 token 匹配，不再误伤 request id 中的数字子串。
- `MarkClassified` 对 `KindInvalidRequest` 不再降低 Adaptive 座位权重。
- 流式心跳在写锁内 Flush 后立即标记 headers 已提交，避免 failover 与已刷出的身份头竞态。
