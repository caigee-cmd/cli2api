### English

- Provider-granted API keys now apply the same grant filter to document-only aggregation definitions, so `/v1/models` does not expose a logical model whose reachable members are outside the key's provider scope.

### 中文

- 使用供应商授权的 API 密钥现在会对仅以 document 保存的聚合定义应用同样的授权过滤，避免 `/v1/models` 暴露超出密钥供应商范围的逻辑模型。
