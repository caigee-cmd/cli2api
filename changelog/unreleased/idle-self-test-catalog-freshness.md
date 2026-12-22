### English

- Console model catalog reads now fill missing or aged snapshots in the background for both pool-wide and account-scoped views, so slow provider `/models` calls no longer block the page while aging catalogs still refresh without gateway traffic.
- Add an opt-in idle self-test that sends at most one one-token, reasoning-disabled probe after a long quiet period. It prefers confirmed free models, respects a daily budget, skips while a live request is in flight, and never applies cooldowns or writes request logs.
- Document the idle self-test and paid-fallback environment variables in the deployment guide.

### 中文

- 控制台模型目录读取现在会对全池和单账号的缺失/过期快照在后台补齐，慢速供应商的 `/models` 不再阻塞页面，同时即使没有网关流量也会让老化目录继续刷新。
- 新增可配置的空闲自检：长时间无请求后最多发送一个单 token、关闭推理的探测请求；优先使用已确认免费模型，遵守每日预算，有真实请求在途时跳过，且不会写入冷却或请求日志。
- 在部署文档中补充空闲自检与付费回退环境变量说明。
