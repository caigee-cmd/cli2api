### English

- SQLite now uses one dedicated writer plus four query-only WAL readers. Long request-log, usage, and cost aggregations no longer occupy the connection used by asynchronous request-log writes, so a slow console query cannot back up and drop the log queue.

### 中文

- SQLite 现在使用 1 个专用写连接和 4 个只读 WAL 连接。耗时的请求日志、用量与成本聚合不再占用异步日志写入所需的连接，控制台查询变慢时不会拖满并丢弃日志写队列。
