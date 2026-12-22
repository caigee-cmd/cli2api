### English

- Bare pooled models no longer stop at an exhausted sticky provider when another provider can serve the same model; explicit provider-prefixed routes stay pinned.
- Successful daily check-ins and student-credit claims refresh the real account quota even if the console request is canceled or disconnected.
- Providers without a quota endpoint now refresh health and catalog cleanly, show an explicit unsupported-quota state, and never fabricate a zero balance.

### 中文

- 裸模型在粘性供应商额度耗尽时，会继续尝试其他可服务同一模型的供应商；显式带供应商前缀的请求仍保持锁定。
- 每日签到或学生积分领取成功后，即使控制台请求被取消或断开，也会继续刷新账号的真实额度。
- 没有额度接口的供应商现在会正常刷新状态和目录，明确显示“未提供额度接口”，绝不伪造零余额。
