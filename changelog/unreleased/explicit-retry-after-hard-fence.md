### English

- Explicit upstream `Retry-After` or reset hints now open the model cooldown on the first failure, matching the in-process WorkBuddy 6004 behavior for worker/HTTP adapters.
- An unhinted 429 still uses the soft-open fuse, so transient capacity noise does not immediately park a healthy account.

### 中文

- 上游明确返回 `Retry-After` 或重置时间时，worker/HTTP adapter 现在也会在首次失败立即写入模型冷却，与 WorkBuddy 6004 的行为一致。
- 没有明确提示的 429 仍使用软熔断，避免一次瞬时容量抖动就让健康账号离线。
