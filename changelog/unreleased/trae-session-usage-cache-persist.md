### English

- Trae session billing baselines for cache-token enrichment now persist across process restarts, so the first chat after a restart can still report real cache hits via cumulative delta instead of falling back to SSE zeros.
- Trae chat now records per-request credits from the session billing credits_float delta (same enrich path), so Usage / Cost / request logs can show Trae credit consumption instead of always staying empty.
- Trae account cards still meter General credits only, and now also show Work credits as a separate detail line for dashboard reconciliation.

### 中文

- Trae 会话计费基线现会在进程重启后保留，重启后的首轮聊天仍可通过累计差值回填真实缓存命中，而不必回退到 SSE 的零值。
- Trae 聊天现从会话计费的 credits_float 差值记录单次请求积分（与缓存回填同路），Usage / Cost / 请求日志可显示 Trae 积分消耗，不再始终为空。
- Trae 账号卡仍只用通用积分做主计量，同时另行展示 Work 专属积分，方便与官网用量页对账。
