### English

- Concurrent Qoder catalog requests share one upstream refresh and respect each caller's deadline. An empty refresh preserves the last model list used for routing.
- Translated Responses streams keep the same item IDs, content order, and tool call IDs from the first event through the final response. Text events include the empty `logprobs` array expected by Responses clients when scores are unavailable.

### 中文

- 并发的 Qoder 模型目录请求只发起一次上游刷新，各自遵守请求时限。上游返回空目录时，路由继续使用上一次取得的模型列表。
- 转换后的 Responses 流从首个事件到最终响应保持输出项 ID、内容顺序和工具调用 ID 一致。没有可用的概率数据时，文本事件会发送 Responses 客户端所需的空 `logprobs` 数组。
