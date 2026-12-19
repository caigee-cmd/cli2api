### English

- Session affinity now cross-provider-escapes when the bound provider is fully cooling or has no ready accounts (same as concurrency saturation), so another provider that can serve the model is tried instead of failing closed.

### 中文

- 会话粘性在绑定供应商整组冷却或没有可用账号时会跨供应商逃逸（与并发打满一致），从而改试仍能服务该模型的其他供应商，而不是直接失败。
