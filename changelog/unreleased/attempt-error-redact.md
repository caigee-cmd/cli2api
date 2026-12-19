### English

- Attempt history and `ExecutionError.Error()` always redact credential shapes; failover/probe paths no longer persist raw `err.Error()` into request attempts.

### 中文

- 请求尝试记录与 `ExecutionError.Error()` 一律脱敏凭证形态；failover/探测路径不再把原始 `err.Error()` 写入 attempt 历史。
