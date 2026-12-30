### English

- Legacy Qoder worker health checks now require the worker API key. The gateway's runtime and login probes send it automatically.
- Secure SQLite startup protects the data directory and database on Unix, and stops with a clear error when existing permissions cannot protect account data.
- Streamed tool names remain complete when upstreams split them across SSE events for Chat Completions, Messages, and Responses clients.

### 中文

- 旧版 Qoder Worker 健康检查现需 Worker API 密钥，网关运行时与登录探测会自动携带。
- Unix 安全 SQLite 启动会保护数据目录和数据库权限；无法保护账号数据时会以明确错误停止。
- 上游将工具名拆分到多个 SSE 事件时，Chat Completions、Messages 和 Responses 客户端仍会收到完整名称。
