### English

- Trae CN streaming and non-streaming chat now backfill missing or zero cache-token counts from the session billing API after the response ends (bounded under one second, fail-closed), so OpenAI Chat, Anthropic Messages, and Responses clients and request logs show real cache hits; set `CLI2API_TRAE_CACHE_ENRICH=0` to disable.

### 中文

- Trae CN 的流式与非流式聊天会在响应结束后从会话计费接口回填缺失或为 0 的缓存 token 计数（总耗时限制在 1 秒内，失败时保留原始用量），让 OpenAI Chat、Anthropic Messages、Responses 客户端和请求日志显示真实缓存命中；可设置 `CLI2API_TRAE_CACHE_ENRICH=0` 关闭。
