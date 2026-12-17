### English

- Start the v2 Spec+Hooks kernel: Provider Spec YAML for all adapters, shared conformance C1–C8 (fixture mode), engine switches (`CLI2API_ENGINE` / per-provider / PCT), and Custom `provider-spec-v1` dual-read with light save checks.
- Zhipu Spec+Hooks `PrepareBody` is no longer identity: force SSE, sanitize gateway `tool_result_*`, and rewrite `developer`→`system`, with legacy/shadow/v2 engine parity.
- Kimi / FreeMilk / OpenCode / OpenAI-compat Spec+Hooks `PrepareBody` likewise leave identity: force SSE (Kimi also forces `stream_options.include_usage`), sanitize wire fields, and rewrite `developer`→`system` where required.

### 中文

- 启动 v2 Spec+Hooks 内核：全部适配器的 Provider Spec YAML、统一 conformance C1–C8（fixture）、引擎开关（`CLI2API_ENGINE` / 按供应商 / PCT），以及 Custom `provider-spec-v1` 双读与保存时轻量校验。
- Zhipu Spec+Hooks `PrepareBody` 不再是 identity：强制 SSE、清洗网关 `tool_result_*`、`developer`→`system`，并与 legacy/shadow/v2 引擎对齐。
- Kimi / FreeMilk / OpenCode / OpenAI-compat Spec+Hooks `PrepareBody` 同样离开 identity：强制 SSE（Kimi 另强制 `stream_options.include_usage`）、清洗出线字段，并在需要时 `developer`→`system`。
