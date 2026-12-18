### English

- MiniMax Code now reuses a stable `X-Mavis-Session-Id` per account and conversation so Claude Code / MiniMax multi-turn prefixes can hit prompt cache instead of minting a new session every request.
- Codex and Meta Muse `prompt_cache_key` / session ids now prefer the gateway conversation key (falling back to account-scoped) so multi-turn harness prefixes stay on one cache lane.
- When Claude Code hits WorkBuddy through `/v1/messages` (Anthropic→chat rebuild), WorkBuddy fills `cache_retention=long` if still unset so the lost Anthropic `cache_control` still gets a cache lane; explicit client/env values win.
- QwenWork now pins `session_id` to the account/conversation instead of minting a new id every request.
- CodeArts `prompt_cache_key` / `chat_id` now prefer the gateway conversation key (falling back to the first-user hash) so multi-turn prefixes stay on one cache lane.
- Command Code now reuses a stable `x-session-id` per account and conversation instead of minting a new id every request.

### 中文

- MiniMax Code 现在按账号与会话复用稳定的 `X-Mavis-Session-Id`，让 Claude Code / MiniMax 多轮前缀能命中 prompt cache，而不再每次请求换新 session。
- Codex 与 Meta Muse 的 `prompt_cache_key` / session id 优先使用网关会话键（否则回退账号作用域），让多轮 harness 前缀落在同一缓存道。
- Claude Code 经 `/v1/messages` 打到 WorkBuddy（Anthropic→chat 重建）时，若仍未设置则补 `cache_retention=long`，弥补丢失的 Anthropic `cache_control`；客户端/环境变量显式值优先。
- QwenWork 现在按账号/会话固定 `session_id`，不再每次请求换新 id。
- CodeArts 的 `prompt_cache_key` / `chat_id` 优先使用网关会话键（否则回退首条 user 哈希），让多轮前缀落在同一缓存道。
- Command Code 现在按账号与会话复用稳定的 `x-session-id`，不再每次请求换新 id。
