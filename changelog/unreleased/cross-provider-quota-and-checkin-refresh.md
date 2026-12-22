### English

- Bare pooled models no longer stop at an exhausted sticky provider when another provider can serve the same model; explicit provider-prefixed routes stay pinned.
- Successful daily check-ins and student-credit claims refresh the real account quota even if the console request is canceled or disconnected.
- DevEco now reads its real shared 24-hour/weekly/monthly token quota from the upstream usage endpoint; genuinely unsupported providers show an explicit unavailable state and never fabricate a zero balance.

### 中文

- 裸模型在粘性供应商额度耗尽时，会继续尝试其他可服务同一模型的供应商；显式带供应商前缀的请求仍保持锁定。
- 每日签到或学生积分领取成功后，即使控制台请求被取消或断开，也会继续刷新账号的真实额度。
- DevEco 现在会读取上游真实的 24 小时/周/月共享 Token 额度；确实没有额度接口的供应商会明确显示不可用，绝不伪造零余额。
