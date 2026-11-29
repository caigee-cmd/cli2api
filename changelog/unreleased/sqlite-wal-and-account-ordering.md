### English

- SQLite now runs in WAL mode with a small read pool and `synchronous=NORMAL`: request-log writes no longer fsync on every commit (about 134× faster single-row commits on a 12-core host), and console reads no longer queue behind writes (about 12× faster parallel reads).
- Account lists break `created_at` ties by insertion order, so the console no longer reshuffles accounts created within the same clock tick.

### 中文

- SQLite 改用 WAL 模式并启用小连接池、`synchronous=NORMAL`：请求日志写入不再每次提交都 fsync（12 核机器上单行提交约快 134 倍），控制台读请求也不再排在写锁后面（并发读约快 12 倍）。
- 账号列表在 `created_at` 相同时按插入顺序兜底，控制台不会再把同一时刻创建的账号乱序。
