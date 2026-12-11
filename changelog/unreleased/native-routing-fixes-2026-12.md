### English

- Failover now exhausts every eligible account by default. `QODER_MAX_RETRY_ACCOUNTS=0` means "all candidates"; only a positive value caps the attempt budget.
- A dial, TLS, or connection-reset failure now fails over to the next account without cooling the account. A request fails only after every eligible account has been ruled out.
- Aggregated model pools now treat `max_attempts=0` as exhaustive: every eligible member/account is tried before the route fails. New dispatch groups default to 0; a positive value remains an explicit operator cap.
- Custom endpoints now have a first-byte deadline (60s), a stream idle deadline (90s), and a non-stream total deadline (15m). A dead relay no longer leaves a request hanging with no error.
- Function names are normalized to the portable upstream alphabet before dispatch and restored to the client's original names in both streaming and non-streaming replies, preventing InferHub/CodeArts-style `400 Invalid request parameters` on dotted names.
- `accounts.CanonicalModelID("")` no longer returns `auto`. A failed alias lookup used to become an accidental alias to the auto model; with `auto` enabled, restricted accounts appeared to serve every catalog entry. Dangling aliases now keep the native model ID in routing and in the public model list.
- `/v1/models` keeps models an account has actually served when the latest provider snapshot omits them; a dangling alias now falls back to the native model ID instead of shadowing a valid route.
- Added `GET /api/models/coverage`, a read-only reconciliation of catalog models, proven models, enabled allowlists, and aliases. It reports dangling aliases, missing enabled models, empty/unknown/stale catalogs without blocking requests.
- Added `docs/NATIVE_ROUTING_DESIGN.md` describing the catalog-first migration: mappings stay, but every native catalog model is routable without an alias, dangling alias targets are reported instead of silently disappearing, and a missing mapping falls back to the exact upstream model ID.

### 中文

- 故障转移默认改为穷尽所有可服务账号。`QODER_MAX_RETRY_ACCOUNTS=0` 表示“全部候选”，只有显式正数才会限制尝试次数。
- dial、TLS、连接重置这类传输失败现在会继续尝试下一个账号，但不冷却账号；只有当所有可服务账号都被排除后才返回失败。
- 自定义端点增加首字节 60s、流空闲 90s、非流式整体 15m 三层超时；上游中继假死不会再让请求无错误地一直挂起。
- 聚合模型池的 `max_attempts=0` 现在表示穷尽：所有可服务成员/账号都尝试后才失败。新建调度组默认使用 0，正数仍是操作员显式上限。
- `accounts.CanonicalModelID("")` 不再返回 `auto`。以前一次别名未命中会变成指向 auto 的“幽灵别名”；启用 auto 的受限账号因此看起来能服务所有目录模型。现在悬空别名会保留原生模型 ID，路由和模型列表都不会被它遮蔽。
- `/v1/models` 会保留账号实际成功服务过、但最新目录快照遗漏的模型；悬空别名回退到原生 ID，不再遮蔽有效路由。
- 新增 `GET /api/models/coverage` 只读对账，报告目录、已成功服务模型、启用白名单和别名之间的覆盖缺口，不阻断请求。
- 工具函数名在发出前统一成上游可移植字符集，流式和非流式响应都会还原成客户端原名，避免 `foo.bar` 这类名字触发 InferHub/CodeArts 的 `400 Invalid request parameters`。
- 新增 `docs/NATIVE_ROUTING_DESIGN.md`，说明“目录优先、映射覆盖”的迁移方案：保留别名和聚合成员，但目录里的每个原生模型无需别名即可路由；别名目标缺失会进入覆盖报告而不是静默消失；映射未命中时按上游原生 ID 兜底。
