### English

- Cross-provider aggregation now treats WorkBuddy code 11102 as account-local model unavailability, evicts that model from the affected account, and fails over to the next provider instead of returning a terminal invalid-request error.
- Per-attempt request details now retain the classified upstream error code and concrete route model, making failover chains such as `11102 → success` visible in the console.
- An unavailable model is held off on that account for 15 minutes so a stale upstream catalog cannot immediately re-enable the same dead deployment.

### 中文

- 跨供应商聚合现在会把 WorkBuddy 的 11102 识别为账号侧模型不可用，从该账号剔除此模型并切换到下一供应商，不再错误返回不可重试的请求错误。
- 请求 attempt 明细现在会保存分类后的上游错误码和实际路由模型，控制台可以直接看到 `11102 → 成功` 这类故障转移链路。
- 某账号上的不可用模型会进入 15 分钟模型级负缓存，避免上游陈旧目录刷新后立即重新启用同一个失效部署。
