### English

- Qoder streams no longer come back empty when the upstream head frame is malformed: the first-frame check and the relay now agree on which frames count as content.
- Upstream error code and message survive when the Cosy body is a plain string instead of a JSON object, so a failed request reports the real reason instead of a generic error.
- Qoder streaming does less work per frame: one decode pass for the head check, one walk for tool-tag recovery, and a table-driven request-body encoder.
- Every streaming request holds a smaller read buffer while waiting for the first upstream event, cutting per-request memory on the shared relay path.

### 中文

- 上游首帧格式异常时，Qoder 流式响应不再返回空内容：首帧判定与转发对「哪些帧算有效内容」的口径已经一致。
- Cosy body 为纯字符串而非 JSON 对象时，上游错误码与错误信息不再丢失，失败请求会给出真实原因而不是笼统报错。
- Qoder 流式每帧开销更低：首帧判定只解码一次，工具标签恢复只遍历一次，请求体编码改为查表。
- 等待上游首个事件期间，每个流式请求占用的读缓冲更小，公共转发链路的单请求内存下降。