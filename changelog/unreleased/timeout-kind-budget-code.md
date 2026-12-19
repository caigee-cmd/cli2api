### English

- Stream first-byte / idle / non-stream timeout peer hops now consume the `Timeout=4` KindBudget lane (via Classify `Code`) instead of `Unavailable=8`, so hung seats cannot stack more than four ~TTFB waits per request.

### 中文

- 流式首字节 / 空闲 / 非流式总超时的账号跳转现在按 Classify 的 `Code` 消耗 `Timeout=4` KindBudget，而不再误用 `Unavailable=8`，避免单个请求在挂起座位上叠超过四次约 TTFB 等待。
