### English

- Request-log stats aggregation now uses the dedicated query-only SQLite reader pool as well, so dashboard statistics cannot occupy the connection used by asynchronous log writes.

### 中文

- 请求日志统计聚合现在同样使用只读 SQLite 连接池，控制台统计查询不会再占用异步日志写入所需的连接。
