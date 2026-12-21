### English

- Console authentication now rate-limits repeated invalid key attempts per direct peer, returning `429` with `Retry-After` while leaving successful console traffic untouched.

### 中文

- 控制台认证现在会按直连客户端对连续无效密钥尝试进行限流，返回带 `Retry-After` 的 `429`，同时不影响正常成功请求。
