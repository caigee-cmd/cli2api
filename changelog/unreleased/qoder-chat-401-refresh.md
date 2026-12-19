### English

- Qoder Direct chat retries once after HTTP 401/403 by calling Bridge `ForceRefresh` (and invalidating OpenAPI bearer when needed) before surfacing auth cool-down, matching the check-in path.

### 中文

- Qoder Direct 聊天在 HTTP 401/403 后先走 Bridge `ForceRefresh`（必要时使 OpenAPI bearer 失效）再重试一次，与签到路径一致，避免可刷新会话被直接冷却。
