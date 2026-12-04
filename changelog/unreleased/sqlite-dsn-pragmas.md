### English

- Move the SQLite `busy_timeout` setting into the connection DSN so it is applied on every connection opened after an idle recycle or connection-level error, instead of only on the first pooled connection. Lock contention now waits up to 5 seconds before returning `SQLITE_BUSY`, matching the existing `foreign_keys` DSN fix.

### 中文

- 将 SQLite `busy_timeout` 设置下沉到连接 DSN，使其在空闲连接回收或连接级错误后新开的每一条连接上都生效，而不再只作用于首个池内连接。锁竞争时会先等待最多 5 秒再返回 `SQLITE_BUSY`，与既有的 `foreign_keys` DSN 修复保持一致。
