### English

- Outbound Spec+Hooks prepare is exclusive: `engine.ApplyOutbound*` / `MaybePrepareJSON` always run transforms (empty IDs stay identity). `CLI2API_ENGINE` is ignored for prepare (always ModeV2). Ingress IR and route `SelectStateful` remain exclusive.

### 中文

- 出站 Spec+Hooks prepare 改为独占：`engine.ApplyOutbound*` / `MaybePrepareJSON` 始终跑 transform（空 ID 仍为 identity）。`CLI2API_ENGINE` 不再影响 prepare（一律 ModeV2）。入站 IR 与路由 `SelectStateful` 保持独占。
