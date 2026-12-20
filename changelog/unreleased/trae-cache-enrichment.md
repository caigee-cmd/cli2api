### English

- Trae CN streaming and non-streaming chat now backfill missing or zero cache-token counts from the session billing API after the response ends (bounded under one second, fail-closed), so OpenAI Chat, Anthropic Messages, and Responses clients and request logs show real cache hits; set `CLI2API_TRAE_CACHE_ENRICH=0` to disable.
- Enrichment now accepts wrapped, camelCase, and numeric-string billing payloads, sends the full Solo device identity headers, and emits throttled redacted diagnostics (failure reason, attempts, elapsed time, masked session id, token counts on mismatch) plus low-volume success lines; set `CLI2API_TRAE_CACHE_ENRICH_DEBUG=1` for a bounded skip-reason debug log.

### 中文

- Trae CN 的流式与非流式聊天会在响应结束后从会话计费接口回填缺失或为 0 的缓存 token 计数（总耗时限制在 1 秒内，失败时保留原始用量），让 OpenAI Chat、Anthropic Messages、Responses 客户端和请求日志显示真实缓存命中；可设置 `CLI2API_TRAE_CACHE_ENRICH=0` 关闭。
- 回填现在兼容带包装层、驼峰命名和数字字符串形式的计费响应，补齐 Solo 设备身份请求头，并输出限流脱敏诊断日志（失败原因、尝试次数、耗时、脱敏会话 ID、token 不匹配时的计数）以及低频成功日志；设置 `CLI2API_TRAE_CACHE_ENRICH_DEBUG=1` 可开启有上限的跳过原因调试日志。
