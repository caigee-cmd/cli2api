### English

- Fail closed when an aggregation key cannot load its logical-model callback, so `/v1/models` never falls back to raw provider rows.
- Keep successful failover attempts visible as warnings instead of terminal errors in request logs and timelines.
- Label temporary `GROUP_CLOSED` catalog probes as deferred while retaining the existing retry backoff and health state.

### 中文

- 聚合密钥无法加载逻辑模型回调时改为失败关闭，`/v1/models` 不再回退到原始供应商目录。
- 成功请求中的故障转移尝试在日志和时间线里显示为警告，不再误显示为终止错误。
- 临时 `GROUP_CLOSED` 目录探测标记为延后，同时保留原有退避和健康状态。
