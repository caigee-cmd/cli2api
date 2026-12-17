### English

- Ordered (priority) dispatch groups now use a true two-level selection. Canvas member/seat order strictly defines priority tiers: while an earlier seat still has a ready account the route never jumps to a later seat. Within one wildcard seat/tier, multiple accounts are chosen by each account's own priority (the account-page weight) plus live health — error EMA, TTFB versus peers, and in-flight utilization — using the same adaptive scorer as the global router. Same-tier session affinity is still honored before scoring, and a failed tier still falls through to the next seat through the existing exclude / tier-budget path.
- In-tier scoring deliberately uses the account weight rather than the wildcard member weight. One wildcard seat shares a single member weight across all of its accounts, so keeping the member resolver would give every sibling the same base score and collapse the choice back to account-ID order. Member weights still drive the non-ordered strategies (weighted round-robin / fill-first) unchanged.
- Added pool-level and canvas-seat (`pickSeats`) regression coverage for the contiguous top-tier prefix, never leaving the top tier, account-weight dominance, health preference, same-tier pin precedence, next-tier fallback after exclusion, and sibling-before-next-seat failover. The lazy catalog refresh test now resets the process-global refresh dedupe gate so repeated `go test -count=N` runs stay isolated.
- The seat editor hint now states the weight scope explicitly: in an ordered group an account weight competes only inside its own provider seat/tier and never crosses seats (an earlier low-weight provider still wins over a later high-weight one), while a plain non-aggregated model pool compares account weight globally across all providers. Contrast tests lock both scopes.

### 中文

- 有序（priority）调度组现在是真正的两级选路。画布成员/座位顺序严格决定优先级层：只要前一个座位仍有就绪账号，就绝不会跳到后面的座位；同一通配座位/优先级层内的多个账号，则按各账号自身的优先级（账号页权重）叠加实时健康（错误 EMA、相对同侪的 TTFB、在途负载）选择，复用全局路由同款自适应评分。同层会话粘性仍优先于评分；某一层失败后仍沿既有的 exclude / tier-budget 机制降级到下一座位。
- 层内评分刻意使用账号权重而非通配成员权重：一个通配座位的所有账号共享同一个成员权重，若继续使用成员解析器，会让所有兄弟账号的基础分相同、选择退化为按账号 ID 排序。成员权重仍照常驱动非有序策略（加权轮询 / 主号优先），不受影响。
- 新增选路层与画布座位（`pickSeats`）回归测试，覆盖最高层连续前缀、绝不跨层、账号权重主导、健康偏好、同层粘性优先、排除后降级到下一层、同座位兄弟账号先于下一座位故障转移；懒加载目录刷新测试也会重置进程级刷新去重 gate，使 `go test -count=N` 重复运行彼此隔离。
- 座位编辑提示现在明确写出权重作用域：有序调度组内账号权重只在所属供应商座位/层内竞争、不跨座位（前面的低权重供应商仍优先于后面的高权重供应商），而不走调度组的普通模型池会跨所有供应商在同一池内统一比较账号权重；新增对照测试锁定这两种作用域。
