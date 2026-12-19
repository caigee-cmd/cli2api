### English

- Kimi orceRefresh reuses a peer-rotated access token under the account lock instead of burning the single-use refresh token again on concurrent 401/403 retries.

### 中文

- Kimi 在账号锁下若对等请求已轮转 access token，则复用存储凭证，避免并发 401/403 重试再次消耗一次性 refresh token。
