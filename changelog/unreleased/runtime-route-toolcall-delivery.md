### English

- Route through a single dispatch plan: reserve the account and update rotation together, keep the provider and region allowed by the request and API key, and skip an incapable member before any upstream attempt.
- Use the selected account and concrete model for cooldowns and stream feedback, including native Responses, and check API-key concurrency before an aggregation classifier can send a request.
- Deliver tool calls from the canonical contract: reject malformed, truncated, or undeclared calls before a success frame or buffered message is written, and keep one call identity from the upstream event through the final frame.
- Record the upstream terminal state and the downstream terminal write separately, propagate flush failures, and classify connect, write, read and first-frame timeouts by the transport stage that actually failed.
- Return only generic or redacted text on public HTTP and SSE errors, sanitize native failure frames, and preserve the upstream `Retry-After` through CORS.
- Add a gateway quality model that separates TTFT, head wait, full and decode throughput, TPOT, and a delivery-completeness verdict, and extend request statistics with TTFT percentiles, an incompletion rate, and average throughput.
- Bound and reclaim the per-request attempt buffer, assign a stable attempt sequence, and log entry rejections with the request ID.
- Priority aggregations rotate among the best-tier targets in member order, `max_attempts` caps dispatches of the requested model across tiers, and previews stay in sync with configured members.
- Keep the public model list consistent with API-key grants and routing, including namespaced models and group names that shadow account aliases, and stop a canceled stream from cooling a healthy account.
- Run bulk account operations fully concurrent, push real runtime state to the console, and show provider, model and cooldown detail for a failed quota refresh.
- Remove the superseded tool-argument helpers in `internal/translate` now that `internal/toolcall` owns parsing, repair and validation.

### 中文

- 路由收敛到单一调度计划：账号预留与轮转一起更新，只使用请求与密钥允许的供应商和地区，能力不满足的成员在上游请求之前就被跳过。
- 冷却与流反馈按最终选中的账号和具体模型记录（含原生 Responses），API 密钥并发在聚合分类器发请求之前就校验。
- 工具调用按规范契约交付：损坏、截断或未声明的调用在成功帧或缓冲消息写出之前就拒绝，同一次调用从上游事件到最终帧保持同一身份。
- 上游终态与下游终态写出分开记录，冲刷失败向上传播，连接、写、读、首帧超时按真实失败的传输阶段归类。
- 公开 HTTP 与 SSE 错误只返回通用或脱敏文案，原生失败帧同样脱敏，上游 `Retry-After` 经 CORS 透出。
- 新增网关质量模型，把首字节、等待响应头、整体与解码吞吐、TPOT 和交付完整性分开衡量；请求统计补充首字节分位、未完成率与平均吞吐。
- 每次请求的尝试缓冲加上限并回收，尝试序号稳定，入口拒绝会带上请求 ID。
- 优先级聚合在最优档位内按成员顺序轮转，`max_attempts` 限制的是所请求模型跨档位的派发次数，预览与配置成员保持一致。
- 公开模型列表与密钥授权、路由保持一致，包含带命名空间的模型和遮蔽账号别名的组名；被取消的流不再冷却健康账号。
- 批量账号操作完全并发执行，控制台收到真实运行状态，配额刷新失败时会指出供应商、模型与冷却情况。
- `internal/toolcall` 接管解析、修复与校验之后，删除 `internal/translate` 中已被取代的工具参数辅助函数。
