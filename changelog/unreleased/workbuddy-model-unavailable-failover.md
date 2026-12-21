### English

- Cross-provider aggregation now treats WorkBuddy code 11102 as account-local model unavailability, evicts that model from the affected account, and fails over to the next provider instead of returning a terminal invalid-request error.

### 中文

- 跨供应商聚合现在会把 WorkBuddy 的 11102 识别为账号侧模型不可用，从该账号剔除此模型并切换到下一供应商，不再错误返回不可重试的请求错误。
