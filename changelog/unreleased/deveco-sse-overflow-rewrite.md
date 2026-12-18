### English

- DevEco streaming now rewrites overflow-shaped SSE frames to OpenAI-compatible `context_length_exceeded` errors (the helpers existed but were only covered by unit tests). Aggregated non-stream collection returns the same classified error.

### 中文

- DevEco 流式路径会把 overflow 形态的 SSE 帧改写为 OpenAI 兼容的 `context_length_exceeded` 错误（此前辅助函数仅有单测、未接入生产）。聚合非流式收集同样返回该分类错误。
