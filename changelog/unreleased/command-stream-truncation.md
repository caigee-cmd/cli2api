### English

- A Command Code stream that the upstream ends without a terminal event (`finish-step` / `finish` / `error`) — whether content was already delivered or not — no longer cools the account down. The cut is reported as `upstream_stream_truncated` and the account stays routable, so one truncated answer no longer turns into a burst of `all accounts are cooling down` failures on a single-account route.
- The Command Code truncation error now reports the shape of the stream it saw (event count, bytes, last event type, whether real content arrived) instead of a constant string, so a cut answer can be told apart from an upstream that aborted before producing anything. Prompt and completion text are never included.

### 中文

- 上游未见终态事件（`finish-step` / `finish` / `error`）就结束的 Command Code 流——无论是否已下发内容——不再冷却账号。该类中断以 `upstream_stream_truncated` 上报，账号保持可路由，单账号路由上的一次截断不会再演变成一串 `all accounts are cooling down` 失败。
- Command Code 的截断错误现在会带上实际观测到的流形态（事件数、字节数、最后一个事件类型、是否出现过真实内容），而不是固定文案，因此可以把「答到一半被切」和「上游什么都没产出就中断」区分开。提示词与生成内容不会写入该信息。
