### English

- Pool-wide model catalog reads (`/api/models`, scheduler/model-pool editors) no longer synchronously refresh the whole pool when any account lacks an L0 snapshot. Missing accounts are filled in the background with one in-flight fill per account and a 30s backoff after failures, so a slow or failing custom `/models` endpoint cannot stall the page or repeatedly probe upstream.
- Account-scoped reads and explicit `refresh=1` remain synchronous; a successful manual refresh clears the failure backoff.
- `Catalog.Status().refreshing` now also reflects background L0 fills; `/api/models` returns `catalog_refreshing: true` while a fill is running, and the model-pool editor and providers pages re-read the list until it settles.
- Catalog projection memo writes now capture the generation before reading the snapshot, so a concurrent L0 merge cannot attach an older projection to a newer generation.

### 中文

- 池级模型目录读取（`/api/models`、调度组/模型池编辑页）在任意账号缺少 L0 快照时不再同步刷新整个账号池；缺失账号改为后台补刷，每个账号同时只跑一个补刷任务，失败后冷却 30 秒，慢或失败的自定义 `/models` 不再卡住页面或反复请求上游。
- 单账号读取与显式 `refresh=1` 仍同步执行；手动刷新成功后清除失败冷却。
- `Catalog.Status().refreshing` 现在也反映后台 L0 补刷；补刷期间 `/api/models` 返回 `catalog_refreshing: true`，模型池编辑页和供应商页会自动重新读取列表直到完成。
- 目录投影 memo 改为先取 generation 再读快照，避免并发 L0 合并时把旧投影记到新的 generation 下。