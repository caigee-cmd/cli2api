### English

- The OpenAI streaming relay no longer decodes every content chunk twice: a frame is JSON-parsed only when it can actually carry `finish_reason` or a `usage` object.
- Relay frames are compacted in place and one outbound buffer is reused for the whole stream, so a 201-event stream now costs about 0.20 ms and 453 allocations instead of 0.77 ms and 4484.
- A final chunk that carries `finish_reason` together with `usage` no longer clears the finish reason. A complete turn without a trailing `[DONE]` was reported to clients as `upstream_stream_incomplete` (HTTP 502) instead of a clean completion.
- Session identity is derived lazily: bodies without any session alias are not decoded into a map, so header-driven agents (Codex and similar) skip a full-body parse of every request. A 128 KB body with a session header costs about 12 µs instead of about 311 µs.
- Tool names that are already portable are no longer decoded and re-encoded on every request, and the Anthropic thinking rectifier returns early for bodies that contain no thinking block or signature.
- The per-request reasoning trace lines are now opt-in behind `CLI2API_REASONING_DEBUG`. The requested and resolved level stay in the request log and in the console, so the two stderr lines per request were duplicate accounting.
- `/v1/models` rejects non-GET methods instead of answering them with a model list, every `405` now carries an `Allow` header, and an unknown `/v1/...` path answers with the JSON error envelope instead of the SPA's plain-text `404 page not found`.
- Request-log retention now runs on its own goroutine. It used to share the drop-on-full write queue, so a busy gateway could silently stop pruning and grow the database without bound.
- Every log line is redacted before it reaches stderr as well as before it reaches the console log ring, so a credential that appeared in a log statement no longer survives in the container log.
- A quota cool-down now triggers a quota re-probe for every provider, not only Devin, so an account parked on a 429 no longer keeps a stale snapshot for the whole cool-down window.
- The console key is now published to `admin-key.txt` in the data directory (mode 0600) instead of being printed to the log. The old line printed only an eight-character prefix and the environment cannot seed the key, so a fresh installation could not be signed into at all; the file is refreshed whenever the key is rotated.
- `/v1/responses` no longer copies and re-parses the whole body to read the declared tool names: the members decoded during validation are reused, which takes that step from about 215 us and 48 KB of allocation to about 14 us and 6.8 KB on a 120-turn Codex body.
- A converted stream no longer keeps the whole completion in memory when the target protocol emits each delta as it arrives: a 200 KB completion costs about 0.9 MB less and converts about 17% faster.
- An account parked by a quota cool-down now recovers as soon as a fresh quota snapshot proves capacity, for every provider and not only Devin.

### 中文

- OpenAI 流式转发不再对每个内容分片解码两次：只有确实可能带 `finish_reason` 或 `usage` 对象的帧才会走 JSON 解析。
- 帧改为原地压缩，整条流复用一个输出缓冲区；201 个事件的流转发开销从 0.77 ms / 4484 次分配降到约 0.20 ms / 453 次分配。
- 最后一个分片同时带 `finish_reason` 与 `usage` 时不再清空结束原因。此前缺少尾部 `[DONE]` 的完整回合会被当作 `upstream_stream_incomplete`（HTTP 502）返回给客户端，而不是正常结束。
- 会话标识改为按需解析：不含任何会话别名的请求体不再被解码成 map，由请求头驱动的 Agent（Codex 等）因此省掉每次请求的整包解析。128 KB 请求体带会话头时耗时约 12 微秒，而不是约 311 微秒。
- 已经合规的工具名不再每次请求都解码再编码；Anthropic thinking 清理器在请求体不含 thinking 块或签名字段时直接返回。
- 每次请求的 reasoning 轨迹日志改为由 `CLI2API_REASONING_DEBUG` 显式开启。请求级别与实际下发级别已经记录在请求日志与控制台中，原来的两行 stderr 属于重复记账。
- `/v1/models` 对非 GET 方法改为拒绝，而不是照样返回模型列表；所有 `405` 响应带上 `Allow` 头；未知的 `/v1/...` 路径返回 JSON 错误结构，而不是 SPA 的纯文本 `404 page not found`。
- 请求日志的保留期清理改到独立 goroutine 执行。它原先共用一个「满了就丢弃」的写队列，繁忙时可能悄悄停止清理，让数据库无界增长。
- 所有日志行在写入 stderr 之前也会先脱敏，与写入控制台日志环一致，因此出现在日志语句里的凭据不会再残留在容器日志中。
- 配额冷却现在会触发所有 provider 的配额重新探测，而不再只有 Devin；被 429 停用的账号不会在整个冷却窗口内一直保留过期快照。
- 控制台密钥改为写入数据目录下的 `admin-key.txt`（权限 0600），不再打印到日志。原来的日志只输出 8 位前缀，而环境变量又无法注入密钥，导致全新安装根本无法登录；密钥轮换后该文件会在下次启动时刷新。
- `/v1/responses` 不再为了读取工具声明而复制并重新解析整个请求体：校验阶段已经解码的成员被直接复用，120 轮 Codex 请求体上这一步从约 215 微秒 / 48 KB 分配降到约 14 微秒 / 6.8 KB。
- 转换流在目标协议逐条下发增量时不再保留整段回复：200 KB 的回复少占用约 0.9 MB，转换速度提升约 17%。
- 因配额冷却被停用的账号，只要新的配额快照证明仍有容量就会立即恢复；这条路径现在覆盖所有 provider，而不只有 Devin。
