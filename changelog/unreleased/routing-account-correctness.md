### English

- Keep restricted `auto` routes within enabled models and preserve provider-native model mappings.
- Let confirmed free models route through quota-only account cooldowns while keeping paid models blocked.
- Preserve provider-reported quota snapshots for force-ready accounts and retain explicit-zero Qoder add-on/resource package facts. Use authoritative aggregate windows when supplied and validate live credit packages when they are the provider's quota evidence.
- Keep check-in status refreshes separate from real claim timestamps, and fail over explicit model-not-found responses to another mapped member.
- Fail over on explicit upstream SSE errors before committing response headers, and automatically re-probe temporarily unavailable in-process accounts with bounded backoff.
- Keep sticky capacity escape inside the bound provider and region, and do not spend an attempt when another request wins the last in-flight slot.
- Use alternate enabled members for restricted `auto` requests when the first member is model-cooled, including a confirmed free member during quota-only cooldown.
- Do not repeat a scheduled or manual claim after a same-day upstream status sync confirms that check-in already succeeded.
- Parse complete SSE frames across first-event probing, OpenAI-compatible relays, and native Anthropic relays, preserving multi-line usage, finish reasons, tool calls, and terminal errors while ignoring null error markers.
- Revalidate healthy quota snapshots every 30 minutes, serialize post-check-in forced credit reads with ordinary quota samples, and prevent a slower read-only check-in status probe from overwriting a completed claim.
- Keep first-time account catalog reads off the request path, reuse failure backoff for missing catalogs, and stamp catalogs with the client version selected before the upstream call so concurrent version promotions remain visibly stale until refreshed.

### 中文

- 受限账号的 `auto` 只从已启用模型中选择，并保留供应商原生模型映射。
- 已确认免费的模型可以穿过仅额度冷却，付费模型仍保持拦截。
- force-ready 账号保留上游真实额度快照和 Qoder 附加额度；有聚合额度窗口时以窗口为准，只有以额度包作为证据时才检查有效期和积分单位。
- 签到状态同步不再伪造实际 claim 时间，明确的模型不存在错误会切换到其他聚合成员。
- 在提交响应头前识别明确的上游 SSE 错误并尝试故障转移；进程内账号的临时探测失败通过有界退避自动恢复。
- sticky 容量逃逸保持在绑定的供应商和区域内，请求争抢最后一个并发槽位失败时不消耗重试次数。
- 受限账号的 `auto` 会跳过模型级冷却的首选成员，额度冷却时也可选用已确认免费的启用成员。
- 当天的上游签到状态已确认成功后，定时任务和手动入口都不会重复提交 claim。
- 首事件探测、OpenAI 兼容转发和原生 Anthropic 转发都会按完整 SSE frame 处理，正确保留跨行 usage、结束原因、工具调用和终止错误，同时忽略值为 null 的错误标记。
- 健康的额度快照每 30 分钟重新核对，签到后的强制积分读取与普通额度采样串行，较慢的只读签到状态同步不能再覆盖已经完成的真实 claim。
- 账号首次目录读取不再阻塞请求，缺失目录复用失败退避，并按上游请求开始时实际选择的客户端版本打戳，版本提升期间产生的旧目录不会被误标为最新。
