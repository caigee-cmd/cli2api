### English

- Reserve an account and update rotation together. Full accounts do not consume an upstream attempt, and failover cannot leave the provider or region allowed by the request and API key.
- Use the selected account and concrete model for dispatch, cooldowns, and stream feedback, including native Responses and older workers. API-key concurrency is checked before any aggregation classifier can send an upstream request.
- Priority aggregations rotate among available targets in the best tier. `max_attempts` now caps dispatches of the requested model across all tiers, not the attempts per tier.
- Named dispatch groups preserve member order when a Responses request can use either protocol, and honor explicit no-failover errors. Early stream heartbeats do not announce a provisional account.
- Keep nested group listings and previews in sync with configured members. Quota checks use the resolved model, and late successes do not restore models that were explicitly rejected.
- Keep the public model list consistent with API-key grants and routing, including namespaced models and group names that shadow account aliases. Canceled streams no longer cool down healthy accounts, and stale session affinity cannot block a healthy fallback.

### 中文

- 账号选择、占槽和轮转一起提交。满载账号不消耗上游尝试次数，失败回退不会越过请求和 API Key 允许的提供商或区域。
- 派发、冷却和流式反馈使用实际选中的账号和模型，覆盖原生 Responses 和旧 worker。聚合分类请求发往上游前也会先取得 API Key 并发槽。
- 优先级聚合在最高可用档内轮转。`max_attempts` 现在限制请求模型在所有档位的总派发次数，而不是每个档位各自计数。
- 兼容两种协议的 Responses 请求按调度组顺序派发，并遵守明确禁止切换的错误。流式早期心跳不再公布尚未确定的账号。
- 嵌套调度组列表和预览使用当前成员配置；额度按实际模型检查，旧请求晚到的成功不会恢复已明确拒绝的模型。
- 公开模型列表与 API Key 授权和实际派发保持一致，正确处理带命名空间的模型及被调度组占用的账号别名。取消流式请求不会误冷却健康账号，失效的会话粘性也不会挡住健康备选。
