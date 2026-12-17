### English

- In an Ordered (priority) dispatch group, session affinity and account pins can no longer bypass the canvas seat order. A conversation previously bound to a later seat (for example the final custom-API seat reached during an earlier failover) is now routed back to the highest-priority ready seat whenever an earlier seat still has a ready account; affinity is still honored within the same priority tier so multi-turn provider-side session/prefix caching is preserved. Round-robin, weighted, fill-first, least-busy, FEFO and adaptive strategies keep their existing hot-pin behavior, and plain (non-aggregated) routes are unchanged.
- When a sticky pin is overridden by canvas priority, the executor records a dedicated `priority_preempted` escape reason instead of mislabeling it as an upstream failure; the System page renders the last escape reason in the console language (with the raw code as fallback).
- Added regression coverage at both the pool selection layer (cross-tier pin ignored, same-tier pin kept, fallback when earlier seats are down, round-robin pin preserved, resolver-gated condition) and the executor end-to-end path (bound-to-last-seat session is moved to the first seat, rebound there, and stays sticky on the next turn).

### 中文

- 有序（priority）调度组中，会话粘性与账号指定不再能绕过画布座位顺序。此前因某次故障转移被粘到后面座位（例如最后一个自定义 API 座位）的会话，只要更靠前的座位仍有就绪账号，现在会被强制选回最高优先级的就绪座位；同一优先级层内仍保留粘性，以维持多轮对话在供应商侧的会话/前缀缓存。轮询、加权、主号优先、最少忙碌、FEFO、自适应等策略保持原有热钉行为，普通（非聚合）路由不受影响。
- 当粘性绑定被画布顺序覆盖时，执行器会记录专门的 `priority_preempted` 逃逸原因，而不是误标为上游故障；系统页会用控制台语言展示最近一次逃逸原因（未知原因回退显示原始代码）。
- 新增选路层与执行器端到端回归测试：跨层粘性被忽略、同层粘性保留、前座全部不可用时正常兜底、轮询热钉不变、resolver 门控条件，以及“粘在末座的会话被改选首座、重绑并在下一轮保持粘性”的完整链路。
