### English

- WorkBuddy and Trae now single-flight concurrent access-token refreshes per account (same pattern as QwenWork/Codex). Near-expiry chat bursts and 401/Keepalive paths share one upstream exchange so a rotated refresh token is not replayed as session-dead.

### 中文

- WorkBuddy 与 Trae 现按账号单飞并发刷新 access token（与 QwenWork/Codex 同模式）。临近过期的聊天突发与 401/Keepalive 路径共用一次上游交换，避免已轮换的 refresh token 被二次消费判为 session-dead。
