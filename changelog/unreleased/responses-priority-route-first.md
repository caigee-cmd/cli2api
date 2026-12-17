### English

- `/v1/responses` requests now strictly follow the configured aggregation order again: native Responses support is negotiated per selected account instead of filtering routing candidates, so an ordered (priority) group no longer skips earlier WorkBuddy/Trae/CodeArts seats for a later native-capable custom seat, and session affinity pinned to a lower seat is preempted and rebound.

### 中文

- `/v1/responses` 请求重新严格遵守调度组顺序：原生 Responses 能力改为按选中账号逐次协商，不再作为路由候选过滤条件；有序（priority）调度组不会再为了后面支持原生协议的 custom 座位而跳过前面的 WorkBuddy/Trae/CodeArts 座位，粘在低层座位的会话也会被抢回并重新绑定。