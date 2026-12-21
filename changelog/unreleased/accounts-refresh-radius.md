### English

- The accounts page no longer forces an upstream quota refresh for every account on each visit; only accounts that have never reported quota are refreshed, and live events plus the per-card refresh keep the rest current.
- Console cards and fields use HeroUI's documented radius again (8px base, 12px fields) instead of local overrides that produced 30px cards and 8px fields, and the last inline `rounded-md` surfaces now use the rounded-lg tier.

### 中文

- 账号页不再每次进入都强制向上游刷新所有账号的配额：只有从未上报过配额的账号会被刷新，其余依赖实时事件与单卡刷新保持最新。
- 控制台卡片与字段恢复使用 HeroUI 文档规定的圆角（基准 8px、字段 12px），不再用本地覆盖产生 30px 卡片与 8px 字段；剩余内联 `rounded-md` 表面改为 rounded-lg 档位。
