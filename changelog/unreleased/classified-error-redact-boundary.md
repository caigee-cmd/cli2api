### English

- Classified API errors now redact Bearer/sk-/pat_/JWT shapes at the executor boundary (`ClassifyError` / `NewExecutionError`) and again in `WriteClassifiedErr`, so every provider path is covered once without relying on per-adapter redaction.

### 中文

- 分类后的 API 错误现于 executor 边界（`ClassifyError` / `NewExecutionError`）及 `WriteClassifiedErr` 再次脱敏 Bearer/sk-/pat_/JWT，所有 Provider 路径统一覆盖，不再依赖各适配器各自实现。
