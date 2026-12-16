### English

- Rewrote the model-catalog pipeline around a single upstream source of truth: runtime writes each account's rich L0 snapshot through `adapter.Models` (catalog-only client identity from `versionfeed`), and `/api/models` / `/v1/models` only project that snapshot.
- `catalog=upstream` is the pure provider list (no proven/allowlist rows); the default `allowed` view still applies account enables, key grants, proven models, and aggregation.
- Dropped the parallel `CatalogSource` network fetch, wall-clock display TTL cache, and SQLite `catalog_snapshot_v1` warm start. After restart the list fills from the first L0 refresh under the current client version.
- When `versionfeed` promotes a newer catalog client version, accounts on that channel expire and refresh so the console shows the latest upstream models for that identity. Catalog status includes `last_client_version`.
- Pool runtime Upserts keep the rich L0 snapshot; catalog client-version stamps are taken after `adapter.Models` so a degraded fallback to the pinned CLI identity is recorded correctly.
- Qoder catalog rows honor `is_vl` for `supports_images` instead of always advertising vision. Account allow projections are shared between console coverage and gateway filters.

### 中文

- 模型目录链路改为单一上游事实源：runtime 经 `adapter.Models`（`versionfeed` 的目录专用客户端身份）写入每账号富 L0；`/api/models` 与 `/v1/models` 只做投影，不再二次拉取。
- `catalog=upstream` 为纯上游列表（不含 proven/允许列表行）；默认 `allowed` 视图仍应用账号启用、密钥授权、proven 与聚合。
- 删除并行的 `CatalogSource` 网络拉取、展示层墙钟 TTL 缓存，以及 SQLite `catalog_snapshot_v1` 暖启动；重启后由当前客户端身份下的首次 L0 刷新填满目录。
- `versionfeed` 提升到更新的目录客户端版本时，对应账号目录立即过期并重拉，控制台显示该身份下的最新上游模型；目录状态含 `last_client_version`。
- Pool 运行时 Upsert 会保留富 L0；客户端版本戳在 `adapter.Models` 成功后再读取，降级回钉版 CLI 身份时记录正确。
- Qoder 目录按 `is_vl` 声明 `supports_images`，不再一律宣称可看图；控制台覆盖率与网关过滤共用同一套账号 allow 投影。
