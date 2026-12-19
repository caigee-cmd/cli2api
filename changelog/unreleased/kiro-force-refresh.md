### English

- Kiro retries once after HTTP 401/403 by force-refreshing under the account lock with peer short-circuit, so a still-dated but rejected access token can rotate before the account is cooled.

### 中文

- Kiro 在 HTTP 401/403 后于账号锁下强制刷新并做对等短路径复用，使仍未过期但被拒绝的 access token 能先轮转，再考虑冷却账号。
