### English

- Console and gateway model lists now collapse residual duplicate rows that share a provider, region and public model ID (for example a live catalog row next to a proven fallback or alias clone), while preserving merged regions, pricing and declared capabilities. Prefixed proven/alias IDs such as `workbuddy/deepseek-...` now match the bare catalog ID instead of producing a second row.
- A successful check-in — including bulk "check in all", scheduled runs and same-day replays — refreshes that account's model catalog, so the console "catalog stale" state clears from the check-in itself without a separate manual account refresh. Failed catalog fetches still leave the previous timestamp and stale warning in place.

### 中文

- 控制台与网关模型列表现在会归并“同供应商 + 同区域 + 同公共模型 ID”的残留重复行（例如实时目录行与 proven 兜底行、别名克隆行并存），并保留合并后的区域、价格与已声明能力；`workbuddy/deepseek-...` 这类带供应商前缀的 proven/别名 ID 也能与裸目录 ID 正确匹配，不再产生第二行。
- 签到成功后（包括一键全部签到、定时签到以及当日重复签到）会同步刷新该账号的模型目录，无需再手动刷新账号即可清除“目录过期”；目录拉取失败时仍保留原时间戳和过期提示。
