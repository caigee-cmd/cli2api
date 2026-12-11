### English

- Streaming and buffered attempts now share one safety layer: response-head deadline, per-read stream idle timer and a separate non-stream total deadline. A provider that accepts a request then stops sending fails over instead of hanging the client forever.
- Provider-specific timeout copies were removed or delegated to the shared guard; legacy `QODER_STREAM_TTFB_MS`, `WORKBUDDY_STREAM_TTFB_MS` and `CLI2API_CUSTOM_*` variables still work as explicit overrides, while a bare deployment follows one global policy.
- A stream that already sent response headers no longer aborts the HTTP connection on relay error. It records the account failure and finishes with a structured error event plus `[DONE]` when possible.
- Client cancellation and an individual attempt deadline are now distinguished, so an upstream timeout triggers failover instead of being reported as the client giving up.
- Native OpenAI non-stream responses now keep every unknown top-level and nested field, restore the public model name and portable tool names, and feed usage back into request logs.
- A provider adapter panic is isolated to that account attempt and becomes failover-classified upstream unavailability, instead of tearing down the request handler.
- The literal model `auto` remains a routing wildcard, but dispatch now falls back to the selected account's first concrete catalog model when that account does not advertise `auto`; this stops errors such as `codearts model is required` without changing the client-facing model.
- OpenAI raw-body rewrite now keeps top-level members as raw JSON while repairing only `messages`, so large integers and provider-private values no longer round-trip through float64.

### 中文

- 流式与非流式尝试现在共用同一套安全层：响应头截止时间、按每次读取重置的流空闲计时器、独立的非流式总时限。上游接了请求却不再吐数据时会故障转移，而不是让客户端一直卡住。
- 各 provider 自行复制的超时实现已删除或改为委托共享守卫；旧的 `QODER_STREAM_TTFB_MS`、`WORKBUDDY_STREAM_TTFB_MS` 和 `CLI2API_CUSTOM_*` 仍可作为显式覆盖，默认部署只跟随一套全局策略。
- 已经发出响应头的流在转发错误时不再中断 HTTP 连接；它会记录账号失败，并尽量补发结构化 error 事件和 `[DONE]` 正常收尾。
- 客户端取消与单次 attempt 超时现在分开判断，上游超时会触发故障转移，不会再被误报成客户端主动放弃。
- 原生 OpenAI 非流式回写会保留全部未知顶层与嵌套字段，还原公开模型名和可移植工具名，并把 usage 写回请求日志。
- provider adapter 的 panic 被隔离为单次账号失败，归类为可故障转移的上游不可用，不再把整个请求处理链打断。
- 字面模型名 `auto` 仍作为路由通配符，但派发时如果目标账号没有声明 `auto`，会回退到该账号目录里的第一个具体模型；既避免“codearts model is required”这类错误，也不改变客户端看到的模型名。
- OpenAI 原始请求体重写现在把顶层字段保留为原始 JSON、只修复 `messages`，大整数和 provider 私有数值不会再经过 float64 往返而丢精度。
