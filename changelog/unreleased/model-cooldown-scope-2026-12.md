### English

- Cooldowns are now account + model scoped for every model-attributable failure, not only rate limits: a 5xx, timeout, or empty stream on one model no longer parks the whole account for the other models it still serves.
- A rate limit on the real `auto` catalog model stays model-scoped instead of collapsing into an account-wide cooldown, and a success on `auto` no longer clears every model's cooldown.
- Auth, quota, and worker-readiness failures remain account-wide. The overview live strip no longer pauses an account slot for a model-only cooldown.
- A successful request on an already-healthy account no longer enqueues a pool-state write, so the hot path stops doing two SQLite writes per success.
- Routing snapshots handed to the executor and console are deep copies, so a cooldown written by a concurrent request cannot race a reader of the previous snapshot.
- The gateway keeps more idle upstream connections, and the lazy catalog-refresh gate is bounded, so repeated requests reuse connections and an invalid model name cannot grow process memory.

### 中文

- 冷却现在按「账号 + 模型」隔离到所有能归属到具体模型的失败，不再只限限流：某个模型的 5xx、超时或空流不会再让同账号的其他模型一起停摆。
- catalog 里真实存在的 `auto` 模型限流也按模型冷却，不再退化成整号冷却；`auto` 成功一次也不会再清掉所有模型的冷却。
- 认证、额度、worker 就绪类失败仍然整号冷却。概览实时队列不再因为单个模型冷却而暂停整个账号槽。
- 已经健康的账号成功一次后不再排队写一次池状态，成功热路径不再每个请求产生两次 SQLite 写入。
- 交给执行器和控制台的池快照改为深拷贝，并发请求写入的冷却状态不会和上一份快照的读取发生数据竞争。
- 网关会保留更多上游空闲连接，懒刷新 catalog 的节流表也加了上限，连续请求可以复用连接，错误模型名也不会让进程内存持续增长。
