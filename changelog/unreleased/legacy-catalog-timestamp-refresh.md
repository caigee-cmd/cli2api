### English

- Treat populated account model catalogs without a refresh timestamp as stale for non-blocking console reads, so they receive background refreshes even when gateway traffic is idle.

### 中文

- 控制台读取时将缺少刷新时间的已有账号模型目录视为过期并安排后台更新，避免网关空闲时目录长期无法刷新。
