### English

- Preserve provider/region/model identity in aggregation members, allow failover across multiple members on the same account, and charge priority failures to the member actually attempted.
- Keep confirmed free models routable after paid quota exhaustion while still blocking paid models, and parse zero-price metadata conservatively for Qoder, QwenWork, and Trae.
- Verify CodeArts and WorkBuddy check-ins against upstream state, refresh real quota and billing caches after claims, and clear only auth cooldowns after a successful check-in.
- Coalesce catalog refresh fan-out to avoid per-request goroutine churn, and make fixed-version release refreshes carry build markers with safe rollback capability negotiation.

### 中文

- 聚合成员保留供应商/区域/模型真实身份，支持同一账号内多成员故障切换，并把优先级失败记到实际尝试的成员。
- 付费额度耗尽后仍可路由已确认的免费模型，同时继续拦截付费模型，并对 Qoder、QwenWork、Trae 的零价元数据做保守解析。
- CodeArts 与 WorkBuddy 签到按上游状态核实，领取后刷新真实额度与计费缓存，签到成功只清除认证冷却。
- 合并模型目录刷新扇出，避免每个请求制造额外 goroutine，并让固定版本发布刷新携带构建标记与安全的回滚能力协商。
