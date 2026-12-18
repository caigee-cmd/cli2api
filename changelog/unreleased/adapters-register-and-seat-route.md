### English

- Provider Adapter assembly now goes through `adapters.RegisterProviders` (app/console/control no longer import concrete `providers/*`). Cross-seat aggregation order/walk lives in `core/route.OrderSeats` / `WalkSeats`; executor only injects Pool metrics.

### 中文

- Provider Adapter 装配统一走 `adapters.RegisterProviders`（app/console/control 不再直连具体 `providers/*`）。跨 seat 聚合排序/游走抽到 `core/route.OrderSeats` / `WalkSeats`；executor 只注入 Pool 指标。
