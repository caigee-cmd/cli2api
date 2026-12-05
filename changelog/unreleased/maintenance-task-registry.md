### English

- Renew credentials in the background before they expire. An account whose access token is within ten minutes of expiry is refreshed on a five-minute sweep, with per-account backoff (1m, 5m, 30m, 2h); only a definitive auth refusal marks the account `login_required`, after three consecutive failures.
- Add a unified liveness task (default every six hours, configurable, `0` disables it). Providers with a real usage or catalog read (`kiro`, `codex`, `zhipu`, `command`, `opencode`) use it; everyone else falls back to the existing probe. Network errors only count toward the failure total and never paint an account red on the first failure.
- Refresh credits periodically (default every 30 minutes, provider and account overrides, `0` disables it) and keep the existing exhausted-account backoff ladder.
- Move every maintenance job into one task registry: check-in scheduling, WorkBuddy's daily pass, resource sampling, worker liveness, exhausted-quota probing, credential renewal, liveness, periodic credits. Cadence and semantics are unchanged.
- Add the attempt source to the check-in ledger so the console can distinguish a manual click, a scheduled claim, and a catch-up retry.
- Console: a "Background maintenance" card in system settings (probe hours, credit interval, renewal switch), renewal/probe timestamps and failure badges on account cards, and source chips in the check-in history.

### 中文

- 后台在凭据到期前主动续期：距离过期十分钟内即进入五分钟一轮的刷新，单账号失败按 1 分钟、5 分钟、30 分钟、2 小时退避；只有连续三次明确被拒才标记 `login_required`。
- 新增统一探活任务（默认六小时一轮，可配置，`0` 关闭）。有真实用量或目录读接口的供应商（`kiro`、`codex`、`zhipu`、`command`、`opencode`）走该接口，其余回退到原有 Probe；网络错误只累计次数，首次失败不会把账号标红。
- 额度按周期刷新（默认 30 分钟，可供应商级或账号级覆盖，`0` 关闭），并保留已耗尽账号的既有退避梯子。
- 所有维护任务收进统一任务注册表：签到调度、WorkBuddy 每日保活、资源采样、worker 心跳、耗尽额度探测、凭据续期、统一探活、周期额度。周期与语义保持不变。
- 签到台账新增来源列，控制台可区分手动签到、定时签到与补跑。
- 控制台：系统设置新增「后台维护」卡片（探活周期、额度间隔、续期开关），账号卡展示续期/探活时间与失败次数徽章，签到历史显示来源标签。
