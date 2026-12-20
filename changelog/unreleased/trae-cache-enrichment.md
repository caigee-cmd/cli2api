### English

- Trae CN streaming and non-streaming chat now backfill missing or zero cache-token counts from the session billing API after the response ends (bounded under one second, fail-closed), so OpenAI Chat, Anthropic Messages, and Responses clients and request logs show real cache hits; set `CLI2API_TRAE_CACHE_ENRICH=0` to disable.
- Enrichment now accepts wrapped, camelCase, and numeric-string billing payloads, sends the full Solo device identity headers, and emits throttled redacted diagnostics (failure reason, attempts, elapsed time, masked session id, token counts on mismatch) plus low-volume success lines; set `CLI2API_TRAE_CACHE_ENRICH_DEBUG=1` for a bounded skip-reason debug log.
- Session billing totals are cumulative per upstream session, so enrichment now keeps a bounded in-memory per-account/session snapshot and validates the delta from the previous total against SSE input/output and cache counts; the first request for an unseen session falls back and records a baseline, lagging or mismatched rows retry inside the existing one-second bound and realign the baseline, and concurrent enrichment for the same session skips safely instead of misattributing usage.
- Mismatch diagnostics now include redacted response-shape key names (top-level, session record, `extra_info`), cache token counts, and per-request vs delta mode with previous/delta totals so cumulative billing can be confirmed from logs; key names are sanitized and capped, and lines stay throttled.

### 中文

- Trae CN 的流式与非流式聊天会在响应结束后从会话计费接口回填缺失或为 0 的缓存 token 计数（总耗时限制在 1 秒内，失败时保留原始用量），让 OpenAI Chat、Anthropic Messages、Responses 客户端和请求日志显示真实缓存命中；可设置 `CLI2API_TRAE_CACHE_ENRICH=0` 关闭。
- 回填现在兼容带包装层、驼峰命名和数字字符串形式的计费响应，补齐 Solo 设备身份请求头，并输出限流脱敏诊断日志（失败原因、尝试次数、耗时、脱敏会话 ID、token 不匹配时的计数）以及低频成功日志；设置 `CLI2API_TRAE_CACHE_ENRICH_DEBUG=1` 可开启有上限的跳过原因调试日志。
- 会话计费返回的是同一上游会话的累计值，因此回填现在维护有上限的进程内“账号/会话”累计快照，并用当前值相对上次值的增量校验 SSE 输入/输出与缓存计数；首次见到某个会话时会回退并记录基线，账单滞后或不一致会在现有 1 秒上限内重试并在失败后重对齐基线，同一会话的并发回填会安全跳过而不会错配用量。
- 不匹配诊断现在会附带脱敏后的响应结构键名（顶层、会话记录、`extra_info`）、缓存 token 计数，以及单请求/增量模式与上次值/增量值，便于从日志确认累计计费口径；键名会清洗并限长，日志保持限流。
