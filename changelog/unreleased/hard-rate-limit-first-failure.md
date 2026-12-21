### English

- Explicit upstream rate-limit resets now park the affected account/model on the first failure instead of spending a second request inside the soft-open circuit window.
- Generic transient 429/5xx responses keep the existing soft-open behavior, so a single capacity blip does not take a healthy account offline.

### 中文

- 上游明确返回限流重置时间时，首次失败就会对对应账号/模型写入冷却，不再在软熔断窗口内浪费第二次请求。
- 普通瞬时 429/5xx 仍保留软熔断行为，避免一次容量抖动就让健康账号离线。
