### English

- Record the upstream terminal state and the downstream terminal write separately, so a failed end-of-stream write is no longer logged as a successful delivery.
- Classify connect, write, read, and first-frame timeouts by the actual transport stage; a request that may already be on the wire is not replayed on another account.
- Return only generic or redacted text for public HTTP and SSE errors, sanitize native Responses failure frames, and preserve `Retry-After` from direct provider responses and expose it through CORS.
- Bound and reclaim the per-request attempt buffer, assign a stable attempt sequence and kind, and log entry rejections with the request ID.
- Propagate downstream flush failures through every stream relay instead of reporting a successfully delivered terminal frame.

### 中文

- 分别记录上游终态与下游终帧写入结果，终帧写失败不再记成成功交付。
- 按实际传输阶段区分连接、写入、读取与首帧超时；可能已发出的请求不再换号重放。
- 公开 HTTP 与 SSE 错误只返回通用或脱敏文案，原生 Responses 失败帧同样脱敏，并保留直连上游的 `Retry-After`、通过 CORS 暴露该响应头。
- 为每个请求的 attempt 缓冲增加上限与回收，写入稳定的 attempt 序号和类型，并按请求 ID 记录入口拒绝。
- 四条流式转发都传播下游 flush 失败，不再把未送达的终帧记为成功交付。
