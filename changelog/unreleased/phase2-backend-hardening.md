### English

- Forced-SSE non-stream providers now share the stream idle guard, so a stalled collected stream fails over with `stream_idle_timeout` instead of waiting for the long non-stream deadline or cooling the account.
- Provider error classifiers now redact bare hyphenated keys, PATs, user keys, and JWTs consistently; Qoder, Trae, and Codex gained missing 401/402 mapping.
- Cross-protocol translation preserves Responses `temperature`, `parallel_tool_calls`, and JSON mode (`response_format`/`text.format`), stops sending invalid `stop` fields to Responses upstreams, and keeps image URLs in Anthropic/Responses tool results.
- Concurrent provider-settings saves are serialized per provider region, credential export/reveal responses are marked `no-store`, CORS preflight header reflection is sanitized, worker response headers are filtered, and log redaction covers bare key shapes.
- Deployment docs and defaults align: the container runtime uses Node 22, the worker and Go stream first-byte default is 90s, shared stream timeout variables are documented, and FreeMilk is listed in provider tables.

### 中文

- 强制 SSE 的非流式供应商现在共用流空闲保护：收集响应体卡住时会以 `stream_idle_timeout` 失败切换，不再等待较长的非流式总超时或错误冷却账号。
- 供应商错误分类器统一脱敏裸的连字符密钥、PAT、用户密钥与 JWT；Qoder、Trae、Codex 补齐了缺失的 401/402 映射。
- 跨协议转换保留 Responses 的 `temperature`、`parallel_tool_calls` 与 JSON 模式（`response_format`/`text.format`），不再向 Responses 上游发送无效的 `stop` 字段，并保留 Anthropic/Responses 工具结果中的图片 URL。
- 同一供应商区域的并发设置保存已串行化；凭据导出/明文查看响应标记 `no-store`；CORS 预检请求头反射已做白名单清洗；worker 响应头经过过滤；日志脱敏覆盖裸密钥形态。
- 部署文档与默认值对齐：容器运行时使用 Node 22，worker 与 Go 的流首字节默认值统一为 90 秒，补充共享流超时环境变量说明，并在供应商表格中补充 FreeMilk。
