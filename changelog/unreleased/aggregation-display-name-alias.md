### English

- A dispatch group can now be addressed by its console display name as well as its logical model id. A client that sends the dotted display name (for example `deepseek-v4.1-flash`) instead of the hyphenated id advertised by `/v1/models` (`deepseek-v4-1-flash`) now enters the ordered group instead of silently falling through to the unconstrained cross-provider pool under a normal key. The logical id stays authoritative: an exact id that is disabled does not alias to a same-named group, a duplicate display name is ambiguous and is not resolved, and an unknown name keeps the ordinary bare-model route.
- Added resolver coverage for the display-name alias, direct id precedence, ambiguous/disabled/unknown names, and the disabled-id-does-not-alias case.

### 中文

- 调度组现在既可用逻辑模型 ID 调用，也可用控制台展示名调用。客户端若发送点号展示名（例如 `deepseek-v4.1-flash`）而非 `/v1/models` 公布的连字符 ID（`deepseek-v4-1-flash`），现在会正确进入有序调度组，而不是在普通密钥下静默落入不受优先级约束的跨供应商全局池。逻辑 ID 始终优先：被禁用的精确 ID 不会回退到同名组，重复展示名因歧义不予解析，未知名称仍走普通裸模型路由。
- 新增解析器测试，覆盖展示名别名、ID 直接优先、重名/禁用/未知名称，以及“禁用的精确 ID 不回退到同名别名”。
