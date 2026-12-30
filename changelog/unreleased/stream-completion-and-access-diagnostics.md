### English

- Allow failover when an upstream sends an empty assistant role frame before a retryable error.
- Report truncated tool arguments and invalid stream endings without delivering them as completed responses.
- Keep partial replies visible in the console, distinguish stopped replies from successful ones, and show request IDs for troubleshooting. The Raw API tab can test a client key and shows the actual HTTP status.

### 中文

- 上游先发空的助手角色帧、随后返回可重试错误时，仍可切换账号。
- 工具参数截断或流结束无效时，返回错误，避免客户端把它们当成完整结果。
- 控制台保留已收到的回复，区分停止与成功，并显示请求 ID 便于排查。原始 API 页可使用客户端密钥测试并显示实际 HTTP 状态。
