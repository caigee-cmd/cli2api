### English

- Response-side tool-contract mismatches — an undeclared tool name, a schema mismatch, or a violated `none`/`required`/`named` choice, parallel, or call-limit constraint — are now delivered as diagnostics instead of failing the whole turn. The client executor can return a recoverable `tool_result` and let the model self-correct.
- Remaining structural failures (truncated arguments, missing terminal frame, stream/body disagreement, unknown item type, omitted visible call, size limits) still abort the turn, but every tool-turn failure is classified `invalid_request` (request scope): it no longer fails over to another account or cools down this account.
- Incoming request validation stays strict: an undeclared `tool_choice` reference, malformed tool schema, or duplicate tool name still returns a 400.
- Request rows left in `started` or `streaming` after a process restart are reconciled to `incomplete` on boot, so the live view and traffic stats do not keep counting requests that are no longer in flight.

### 中文

- 响应侧的工具契约不符——未声明的工具名、参数 schema 不符，或违反 `none`/`required`/`named` 选择、并行调用、调用数量上限——现在作为诊断随调用交付，不再整轮失败。客户端执行器可返回可恢复的 `tool_result`，让模型自行纠正。
- 其余结构性错误（参数被截断、缺少终态帧、流与响应体不一致、未知条目类型、可见调用被终态省略、超出大小限额）仍会中止本轮，但所有工具轮失败都归类为 `invalid_request`（请求范围）：不再切换到其他账号，也不会冷却本账号。
- 入站请求校验保持严格：`tool_choice` 引用未声明工具、工具 schema 畸形或工具重名，仍返回 400。
- 进程重启后停留在 `started`/`streaming` 的请求记录会在启动时对账为 `incomplete`，避免在线视图和流量统计继续计入已不在飞的请求。
