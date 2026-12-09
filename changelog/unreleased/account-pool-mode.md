### English

- Add a per-account "Pool mode (no cooldown)" switch in the account settings. When on, rate-limit, temporary-unavailable, not-ready and quota errors no longer take the account out of rotation; the request still fails over to another account. Auth failures still cool down, and credit/percent floors still apply. Turning it on clears any cooldown the account already has.

### 中文

- 账号设置新增“池模式（不进入冷却）”开关。开启后，限流、临时不可用、未就绪和配额类错误不再把该账号摘出轮询，请求仍会转到其他账号重试；鉴权失败仍会冷却，积分和百分比保底阈值仍然生效。开启时会同时清掉该账号已有的冷却。
