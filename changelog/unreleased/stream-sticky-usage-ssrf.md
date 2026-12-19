### English

- Mid-stream SSE failures now clear session affinity bindings so the next turn rebinds instead of PreferAccount-thrashing a cooled account.
- OpenAI streams that already committed SSE headers via heartbeat now append `data: [DONE]` after a structured error, matching the mid-stream failure contract so clients do not hang.
- Custom usage-script HTTPS fetches reject private/metadata hosts (and redirects to them) unless `CLI2API_USAGE_FETCH_ALLOW_PRIVATE=1`; loopback remains allowed for local billing endpoints.

### 中文

- 流式中途失败现在会清除会话粘性绑定，下一轮会重新绑定账号，而不是对已冷却账号反复 PreferAccount。
- 已通过心跳提交 SSE 响应头的 OpenAI 流，在结构化错误之后会补写 `data: [DONE]`，与中途失败路径一致，避免客户端悬挂等待终止帧。
- 自定义用量脚本的 HTTPS 请求默认拒绝私网/元数据主机（及重定向到它们的情况），除非设置 `CLI2API_USAGE_FETCH_ALLOW_PRIVATE=1`；回环地址仍可用于本机计费接口。
