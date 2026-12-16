### English

- Incomplete tool rounds keep assistant `tool_calls` and stub empty tool results instead of flattening into user prose.
- WorkBuddy keeps a real non-empty system prompt after WAF fingerprint rewrites; the generic placeholder is only used when no usable leading system remains.
- Vision-capable tool images (`http(s)` / `data:`) stay as `image_url` parts; Qoder fills `chat_context.imageUrls` from message images; thinking flags stay aligned.

### 中文

- 不完整的工具轮次会保留 assistant `tool_calls` 并补空 tool 结果，而不再打成 user 散文。
- WorkBuddy 在 WAF 指纹就地改写后保留真实非空 system；仅在没有可用 leading system 时才用通用占位提示。
- 视觉可用的工具图片（`http(s)` / `data:`）保留为 `image_url`；Qoder 从消息图片填充 `chat_context.imageUrls`；thinking 相关标志保持一致。
