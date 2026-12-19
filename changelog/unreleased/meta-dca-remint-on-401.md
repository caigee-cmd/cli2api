### English

- Meta Muse OAuth accounts remint a fresh chat API key from the stored DCA token once on upstream 401/403 (chat + Responses), with per-account locking so concurrent failures share one mint; pasted key-only credentials stay fail-closed.

### 中文

- Meta Muse OAuth 账号在上游 401/403 时用已存 DCA token 重新铸造一次聊天 API key（chat 与 Responses），并按账号加锁让并发失败共享一次 mint；仅粘贴 key 的凭证仍直接失败。
