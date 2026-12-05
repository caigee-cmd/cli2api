---
id: cli2api-provider-liveness-credits-checkin
title: 供应商账号保活、积分获取与签到机制
scope: [runtime, providers, accounts, console]
status: analysis
read-when: 需要确认某家账号的保活/额度读取/签到调度实际行为，或排查“账号掉线、额度不刷新、当天没签到”时
summary: 按当前代码逐家梳理 15 个 provider 的探活与凭据续期、额度（积分）读取与发放路径、签到能力与调度规则，并列出覆盖缺口。
related: [AGENTS.md, docs/ARCHITECTURE_SUMMARY.md]
last-updated: 2026-12-04
---

# 供应商账号保活、积分获取与签到机制

本文只描述代码当前实际行为，不描述期望行为。provider 清单以 `internal/providers/registry.go` 为准（当前注册 15 家）。

## 一、结论先行

1. **真正独立的“定时保活”只有一条**：WorkBuddy 在本地时间 22:00 之后，每天一轮，按 tick 分批调用 `Refresh` 刷新 token，且只处理开启了 `auto_checkin` 的 WorkBuddy 账号。其余 provider 没有 token 预热循环，凭据续期全部是“下次使用时发现过期就刷”。
2. **事实上的心跳来自签到状态同步**：维护循环每 15 分钟对“有签到策略且适配器注册了 `CheckinStatus`”的账号做一次只读上游读取，覆盖 Qoder、Trae、QwenWork、MiniMax Code、CodeArts、Doubao Work 六家。这条路径会走各家的 `credential()`，token 临近过期会被顺带刷新。WorkBuddy 没有注册 `CheckinStatus`，因此不在这条心跳里。
3. **额度不是持续轮询**：启动时全量探一次，之后只在“额度耗尽 / FEFO 包耗尽 / Devin 配额 429 冷却 / 手动刷新 / 签到成功”时重新拉取。健康账号的额度会停在启动快照，直到被消耗或人工刷新。
4. **签到默认不自动**：新建/导入账号的 `auto_checkin` 默认 false，开启后才进入调度。自动时间不是固定 09:00，而是“上游每日窗口 + 1 小时”（Qoder 为 11:00，其余为 01:00）。
5. **7 家支持签到，但只有 6 家会自动领**：Doubao Work 是**只读**能力，代码禁止向领取接口发写请求——上游在失败时也会扣掉当天奖励且不可恢复，所以只提示去豆包桌面端手动领。

## 二、三条链路的骨架

| 链路 | 触发者 | 频率 | 入口 |
| --- | --- | --- | --- |
| 保活 / 探活 | 启动 `RefreshAll`、维护循环、手动刷新、使用中懒刷新 | 启动一次；worker 30s；状态同步 15min；WorkBuddy 每天 22:00 后 | `internal/runtime/manager_probe.go`、`manager_maintenance.go` |
| 额度（积分）读取 | 启动、手动“刷新额度”、耗尽复探、FEFO 用后刷新、签到成功后 | 事件驱动 + 5min 扫描（带退避） | `manager_probe.go`、`manager_quota.go`、`manager_fefo.go`、`manager_maintenance.go` |
| 签到 | 每 30s tick 判到期；控制台单账号/一键全部；15min 状态校准 | 到期执行 + 只读校准 | `manager_maintenance.go`、各 `internal/providers/*/checkin.go` |

## 三、保活机制

### 3.1 启动顺序

- `internal/app/app.go`：先 `go manager.RefreshAll(context.Background(), false)`，再 `go manager.RunMaintenanceLoop(stop)`。
- `RefreshAll → refreshOne`：
  - in-process provider 走 `adapter.Prober.Probe`；
  - 仍带 `qoder-native-v1` blob 的旧 Qoder 账号走 worker `GET /health`。
  - 只有 ready/hot 才继续并发拉额度与模型目录；额度失败不影响 ready 判定。

### 3.2 维护循环（30 秒一拍，六件事）

| 事项 | 条件 | 约束 |
| --- | --- | --- |
| 签到状态同步 | 距上次 ≥ 15min | 异步、并发 4、单账号 75s 超时；只读，不领奖 |
| 到期签到 | 每拍检查 | 每拍最多处理 2 个账号，账号间 2s + 0–999ms 抖动 |
| WorkBuddy 保活 | 本地小时 ≥ 22 且当天未完成 | 每拍最多 2 个，间隔同上；只处理 `auto_checkin=true` 的启用账号 |
| 资源采样 | 每拍 | 进程 RSS/CPU，供控制台展示 |
| worker 存活 | 每 30s | 连续 3 次 `/health` 失败 → 重启进程 |
| 过期额度复探 | 距上次 ≥ 5min | 只碰 `Exceeded`、FEFO 包耗尽、Devin 429 冷却的账号；按连续耗尽等级退避 |

### 3.3 探活能力矩阵（15 家）

“周期触达”指除启动和手动刷新外，后台是否还会访问上游。

| Provider | 运行时 | `Probe` 实际行为 | 周期触达 |
| --- | --- | --- | --- |
| qoder | child_process（PAT 账号进程内） | PAT：`EnsureFreshSession`，必要时建会话/轮换 token；旧版：worker `/health` | 启动 + 15min 状态同步 + worker 30s |
| workbuddy | in-process | 读 `get-user-resource`，识别 `sessionRevoked`；超时返回 `ErrProbeIncomplete` 且不改状态 | 启动 + 22:00 夜间保活 |
| trae | in-process | 只校验凭据完整度；`credential()` 内临近过期才真的刷新 | 启动 + 15min 状态同步 |
| qwenwork | in-process | 凭据不完整时补 identity，然后本地判 ready | 启动 + 15min 状态同步 |
| minimaxcode | in-process | 拉一次模型目录（真实网关请求） | 启动 + 15min 状态同步 |
| codearts | in-process | 拉当前用户信息（真实网关请求） | 启动 + 15min 状态同步 |
| doubaowork | in-process | 会话初始化（带 TTL 缓存），真实请求 | 启动 + 15min 状态同步 |
| devin | in-process | `FetchUserStatus`（真实请求） | 仅启动（+ 429 冷却时的复探） |
| kimi | in-process | 拉模型目录 + `/me`（真实请求） | 仅启动 |
| zhipu | in-process | 拉模型目录（真实请求） | 仅启动 |
| command | in-process | `whoami`（真实请求） | 仅启动 |
| opencode | in-process | 拉模型目录（真实请求） | 仅启动 |
| kiro | in-process | **纯本地**：凭据能解出就直接 ready | 仅启动（额度读取时才打 AWS） |
| codex | in-process | **纯本地**：ChatGPT 登录凭据没有可读额度 | 仅启动 |
| meta | in-process | **纯本地** | 无 |

### 3.4 凭据续期矩阵

| Provider | 凭据形态 | 刷新触发 | 失败后果 |
| --- | --- | --- | --- |
| qoder | PAT → jobToken（`securityOauthToken` + `refreshToken`），Global 另发 OpenAPI bearer | 每次使用前 `EnsureFreshSession`；401 → `ForceRefresh`；PAT 重新交换兜底 | `IsAuthError` → `login_required` |
| workbuddy | OAuth access + refresh | 使用前 `Refresh`；夜间 `Keepalive` 强制刷新 | session dead → “re-login required” |
| trae | access + refresh + `TokenExpireAt` | `credential()` 内 `needsRefresh` → `ExchangeToken` | refresh 过期 → `login_required` |
| qwenwork | access + 轮换 refresh | `needsRefresh` / 存储 refresh 变化 | 刷新失败 → 认证错误 |
| minimaxcode | access + refresh | 过期或 401 → `refreshToken` | 无 refresh → 需重新登录 |
| codearts | STS 三件套（AK/SK/securityToken）+ **单次** refresh token | `NeedsRefresh` → `refreshCredential` → 落盘 | 落盘失败即请求失败（refresh token 不可复用） |
| kimi / kiro / codex | OAuth access + refresh | 过期或 401 | 无 refresh → 重新登录 |
| devin | 粘贴/登录的 session token | 无 refresh | 掉线 → 重新登录或导入 |
| zhipu / command / opencode / meta | 静态 API Key | 不刷新 | key 失效 → 报错/换 key |
| doubaowork | 粘贴 Cookie | 不刷新 | Cookie 失效 → 重新粘贴 |

### 3.5 旧 Qoder worker 的存活处理

- 30s `GET /health`；连续 3 次失败 → `restartStuckWorker`，带退避重启。
- `/health` 正常但不在路由里（启动时端口还没绑定、或刚重启）→ 2 分钟节流一次“全量 refresh”，同时补模型目录，避免账号永久不可路由。

### 3.6 覆盖缺口（当前代码的真实短板）

| 缺口 | 影响 | 代码依据 |
| --- | --- | --- |
| 除 WorkBuddy 外没有 token 预热循环 | 长期空闲账号的 refresh token 可能先于下一次使用过期（尤其 CodeArts 单次 refresh token、Trae 有明确 `TokenExpireAt`） | `RunMaintenanceLoop` 只调 `KeepaliveWorkBuddy` |
| 健康账号不做周期探活 | 上游改密、风控、封号只能在下次请求时报错才发现 | `refreshStaleQuota` 只选 `Exceeded` / FEFO 耗尽 / Devin |
| Kiro、Codex、Meta 的 Probe 是纯本地判定 | `ready` 不代表服务端可用，卡片可能长期“假在线” | 各自 `Probe` 无网络调用 |
| WorkBuddy 未注册 `CheckinStatus` | 状态卡只能靠真实签到或手动刷新更新，也不在 15min 心跳内 | `workbuddy` 的 `Adapter()` 只挂 `Checkin` |
| Kiro 的 `Usage` capability=false 但仍有 `Quota` | 额度只靠启动、手动刷新或耗尽复探触发 | `registry.go` + `kiro/account.go` |
| 单账号手动签到不带 force | 当日已签到不会重复领（这是正确行为），但也无法用按钮强制复核；复核交给 15min sweep | `control.Accounts.Checkin` → `CheckinAccount(force=false)` |

### 3.7 要让“全部账号真保活”，分两层

- **纯配置即可改善**：给每家账号打开 `auto_checkin`（六家签到 provider 由此进入 15min 心跳）；WorkBuddy 也需打开，才会被夜间保活纳入。
- **需要改代码**（本次未改动）：把周期探活从签到状态同步解耦，做成 provider 级 keepalive 接口（`Probe` + 强制额度刷新），例如每 6 小时一轮；给 WorkBuddy 注册 `CheckinStatus`；给无状态同步的 8 家加一个轻量 `/me` 探活。

## 四、额度（积分）读取

### 4.1 数据来源矩阵

| Provider | 端点 | 口径 / 备注 |
| --- | --- | --- |
| qoder | `GET /api/v2/quota/usage`（+ `/algo/api/v3/user/status`） | 基础额度 + add-on + 资源包三桶；CN 用 COSY token，Global 用 OpenAPI bearer |
| workbuddy | `POST /v2/billing/meter/get-user-resource` | 按 billing packs 汇总 remain/used/total，带包到期时间，供 FEFO |
| trae | `POST api.trae.cn/trae/api/v2/pay/ide_user_ent_usage` | 只取 General 桶；Work 桶解析但不计入 |
| qwenwork | `GET /api/v1/adapter/user/account-context?include=user,plan,quota` | total/used/remaining 缺失时用另一项补 |
| minimaxcode | `POST /matrix/api/v1/commerce/get_membership_info` + `GET /minimax-cloud/api/v1/credit/details` | 会员信息必需，积分明细可选；404 退化为仅套餐 |
| codearts | `GET /snap-manager/v1/statistics/plugin` | 多 meter；主 meter 取 `usageTotalPackageCredit` |
| kimi | `GET {base}/usages` | 404 视为未知，不伪造 0 |
| kiro | CodeWhisperer usage（`fetchUsage`） | 另有 Q 主机的超额开关（overage） |
| devin | `FetchUserStatus` | 日/周剩余百分比窗口 |
| codex | `GET https://chatgpt.com/backend-api/wham/usage` | ChatGPT 登录凭据返回 nil；响应头 `x-codex-*` 也会被记录 |
| zhipu | `GET /api/monitor/usage/quota/limit` | 仅 coding 模式读，普通 API Key 返回 nil |
| command | `GET /alpha/billing/credits` | 5 小时 / 周窗口 |
| opencode | `{origin}/v1/usage`（Go 再回退 `opencode.ai/inference/go/v1/usage`） | Zen 无公开 usage，404 保持未知 |
| meta | 无 | `Quota` 返回 nil，控制台显示“未知” |

### 4.2 五条刷新路径

1. **启动**：`RefreshAll(force=false)`，每个 ready 账号异步拉一次（5s 超时）。
2. **手动刷新额度**：`force=true`，同步等结果；失败以 `QuotaRefreshError` 返回给控制台。
3. **耗尽复探**：`refreshStaleQuota` 每 5 分钟扫描，只处理 `Exceeded`、FEFO 包集合耗尽、Devin 配额 429 冷却中的账号。同一账号连续耗尽按 `5m,5m,5m,15m,30m,1h,3h,6h,12h,24h` 退避，余额恢复即重置等级。
4. **用后刷新**：命中 FEFO 包（按到期先后消耗）的请求结束后，异步刷新该账号；同账号并发请求合并成一次，并补一次尾随刷新。
5. **签到后刷新**：`refreshCheckinQuota`；Qoder 走专用 `QuotaSnapshot(force=true)`，因为奖励落在 OpenAPI add-on 桶。

所有路径按账号走 `quotaFetchGate` 串行，避免较旧的样本覆盖较新的样本。

### 4.3 “积分获取”的三个真实来源

| 来源 | 谁有 | 机制 |
| --- | --- | --- |
| 签到奖励 | qoder、workbuddy、trae、qwenwork、minimaxcode、codearts | 领取后写入额度桶/钱包；成功后立即刷新额度 |
| 每日自动发放 | qwenwork | 服务端每天 0 点发放；活动接口 404 时用钱包/额度差额确认，如实标 `already` 或 `skipped` |
| 学生权益 | codearts | 月度“YYYY年学生专属福利”活动，**只能手动触发** `POST /api/accounts/{id}/student-credit`；不自动代领 |
| 超额额度 | kiro | 不是发放，是 `overage` 开关；plan 积分耗尽后按 cap/rate/current 决定能否继续路由（控制台只允许 Kiro 设置） |

### 4.4 额度对路由的影响

- `Exceeded`、`credit_floor`、`percent_floor` 会把账号从**付费模型**路由中摘掉；免费模型不受 floor 影响。
- 顶层 `Exceeded=false` 但 FEFO 包集合为空余额时，同样视为不可路由，因此必须有耗尽复探，否则新补充的包永远不会回到池里。

## 五、签到机制

### 5.1 能力矩阵

| Provider | 可用 region | 时区 | Checkin | CheckinStatus | 附加能力 |
| --- | --- | --- | --- | --- | --- |
| qoder | global、cn | Asia/Shanghai | ✓ | ✓ | 活动页 campaign 领取 |
| workbuddy | cn（global 无签到） | Asia/Shanghai | ✓ | ✗（方法存在但未注册） | 签到后清 chat 冷却 |
| trae | cn | Asia/Shanghai | ✓ | ✓ | — |
| qwenwork | global、cn | Asia/Shanghai | ✓ | ✓ | 404 回退每日发放确认 |
| codearts | cn-north-4 | Asia/Shanghai | ✓ | ✓ | StudentCredit 手动领取 |
| doubaowork | cn | Asia/Shanghai | ✓ | ✓ | **只读，不领取** |
| minimaxcode | cn、global | Asia/Shanghai | ✓ | ✓ | 带签名网关调用 |
| 其余 8 家 | — | — | ✗ | ✗ | 无签到 |

### 5.2 调度规则

- **开关**：账号级 `auto_checkin`（默认 false）；系统设置 `checkin_disabled_accounts` 决定已禁用账号是否也参与。
- **时间解析优先级**：`account.checkin_time`（手动）> `checkin_auto_time`（上游窗口 + 1 小时）> provider 默认 09:00。
  - 供应商策略 `checkin_auto` 默认 true，会把账号级 `checkin_time` 清空；账号 PATCH 里的 `checkin_time` 也会被剥离。因此**常态就是自动窗口时间**。
  - 新建账号时先写 provider 兜底：Qoder 11:00，其余 01:00；首次状态同步后回写为真实窗口 + 1h。
- **到期判定**：每 30s tick；同一 `HH:MM` 的秒位用账号 ID 的 FNV 哈希抖动到 0–59s；每拍最多 2 个账号，账号间 2s + 0–999ms 抖动。
- **补跑安全网**：02:05、12:05、21:00 三个槽位——当日尚未成功且上次记录早于该槽位时再试一次。
- **幂等**：每个账号一把 `checkinRunning` 锁，重复触发返回“check-in is already running”。
- **当日已完成**（本地 `success`/`already` 且是本日）→ 不再请求上游，只刷新额度；WorkBuddy 额外清冷却。
- **结果落库**：`checkin_records` 追加一行 + `accounts.last_checkin_*`（`source=local`），并发 `events.TypeCheckin`；错误也会记录为 `status=error`，不吞掉。

### 5.3 状态校准（只读）

- 每 15 分钟 `SyncCheckinStatuses`：并发 4、单账号 75s 超时，`source=upstream`，**不写领取历史**。
- **15 分钟宽限**：本地刚成功、上游返回 `unknown` 时保留本地成功；`pending`/`skipped` 在宽限期后才允许覆盖。
- 上游说 `already` 且本地当天没有记录 → 补写 `last_checkin_at`。
- 上游返回的 `earliest` → 换算成 `auto_time` 回写，下一次调度用新窗口。
- **日界保护**：UTC+8 02:00 前，claim 端点返回的“already claimed”可能还是昨天的，记 `unknown` 等 02:05 重试；Qoder 在读状态时 10:00 前把昨日 `CLAIMED` 判为“窗口未刷新”，不误报今日已签。

### 5.4 各家实现要点

| Provider | 读取 | 领取 | 判定与坑 |
| --- | --- | --- | --- |
| qoder | `GET {openapi}/sash/api/v1/me/campaigns` | `POST .../{id}/claim` | 只认 `actionType=CLAIM_BENEFIT`；列表空/无可领按 0、800ms、2s 重试三次；Global 先用 OpenAPI bearer，无果再用 COSY 兜底；`SAME_PERSON_ALREADY_CLAIMED`/`replayed` → already；已 `CLAIMED` 的 grant 会再发一次 claim 判定“回放 or 新领”；404 → skipped“活动未开放”；窗口 10:00 |
| workbuddy | `POST /v2/billing/meter/checkin-activity-status` | `POST /v2/billing/meter/daily-checkin` | 直接信 `today_checked_in`；Global 直接 skipped；`AlreadyCheckedIn` 在 02:00 前 → unknown；成功/已签清冷却 |
| trae | `POST /trae/api/v2/ug/checkin_credits/status` | `POST .../claim` | claim 即使 code=0 也要复查 `checked_in` 才算成功；02:00 前的 already → unknown |
| qwenwork | `GET /sash/api/v1/me/daily-check-in/status` | `POST .../claim` | 状态机 CLAIMABLE/CLAIMED_TODAY/DISABLED/NOT_STARTED/ENDED；生产 404 时：CN 读 `/api/v1/adapter/user/wallets` 的 `dailyCredits` > 0 → already；Global 只报剩余额度并 skipped |
| minimaxcode | 签名 `GET /minimax-cloud/api/v1/signin/status` | 签名 `POST .../claim` | 按 `is_today` + `status`（2 可领 / 3 已领）；`claim_result` 1 成功、2 已领；必须带固定网关签名与 UTC+8 偏移 |
| codearts | 拉活动列表 | 领 campaign | 只自动领“每日签到”和“新人”两类 CREDIT；学生/邀请类即使 `claimable` 也不代领；全部 `credits=0` → already；provisional → unknown |
| doubaowork | `GET /alice/ug/campaign/v3/detail/pc_incentive_task_mvp_v3` | **从不 POST** | 读 `daily_signin.checked_in_today`；未领 → skipped“需去豆包电脑版手动领取”；代码注释明确写请求会消耗当天奖励 |

### 5.5 “今天没签到成功”的排查顺序

1. 账号 `auto_checkin` 是否为 true；账号是否 disabled 且系统未允许禁用账号签到。
2. 该 provider + region 是否有签到策略（WorkBuddy Global、Kiro、Devin 等直接没有）。
3. 当日是否已有本地 `success`/`already`（单账号按钮不会再请求上游）。
4. 是否在窗口前：Qoder 10:00 前、其他家 01:00 前，或处在 02:00 日界未定。
5. 上游活动是否关闭：QwenWork 常见 404、Qoder 404、WorkBuddy `active=false`。
6. 账号是否只读能力（Doubao Work 永远 `skipped`）。
7. 上游风控拒绝（Qoder `claimDenied`、Trae 9074）会记 `error`，不会伪造成功，后续 tick 会重试。

## 六、验证方法

- 控制台账号页：签到状态、`source`（local/upstream）、最近签到记录、额度卡片。
- 日志关键字：`checkin account=`、`checkin status account=`、`qoder-checkin`、`worker liveness`、`workbuddy keepalive`。
- SQLite：`accounts.last_checkin_*`、`accounts.checkin_auto_time`、`checkin_records`。
- 手动动作：单账号“签到”、一键“全部签到”（并发 4）、账号“刷新额度”、CodeArts“学生权益”。

## 七、关键文件索引

| 能力 | 文件 |
| --- | --- |
| 探活 / 全量刷新 | `internal/runtime/manager_probe.go` |
| 维护循环、签到调度、状态校准、WorkBuddy 保活 | `internal/runtime/manager_maintenance.go` |
| 额度抓取与闸门 | `internal/runtime/manager_quota.go`、`manager_quota_gate.go`、`manager_fefo.go` |
| 超额开关 | `internal/runtime/overage.go`、`internal/providers/kiro/overage.go` |
| 签到时钟与默认值 | `internal/accounts/checkin.go`、`internal/providers/checkin.go` |
| 能力注册（签到策略、区域、时区） | `internal/providers/registry.go` |
| 各 provider 签到实现 | `internal/providers/{qoder,workbuddy,trae,qwenwork,minimaxcode,codearts,doubaowork}/checkin.go` |
| 签到落库与状态 | `internal/store/store.go`（`RecordCheckin` / `RecordCheckinStatus` / `ListCheckinRecords`） |

## 八、重构后行为（2026-12-04 已落地）

本节覆盖前三节的现状描述；冲突时以本节为准。

**保活**

- 凭据续期进入统一循环：每 5 分钟扫描启用的账号，距离过期 10 分钟内即刷新，单账号 30s 超时，每拍最多 4 个账号、账号间隔 2s+FNV 抖动。失败退避 1m → 5m → 30m → 2h；连续 3 次 typed auth 失败才置 `login_required` 并停止重试。网络/5xx 只累计失败次数。
- 有 `Refresher` 的供应商：workbuddy、trae、qwenwork、minimaxcode、codearts、kimi、kiro、codex。qoder 不设 `Refresher`，沿用 Probe/EnsureFreshSession。
- WorkBuddy 额外保留"每天至少一次强制刷新"，即使没有可解析的 expiry。
- 统一探活（`liveness-probe`）：默认 6 小时，`maintenance_probe_hours=0` 关闭。优先 `Keepaliver`（kiro=Quota、codex=Quota→Models、zhipu/command/opencode=Models），否则 `Prober.Probe`。连续 3 次失败才改状态，auth 才 `login_required`。
- meta / devin / doubaowork 不设 `Keepaliver`：meta 的 Models 可能是本地静态表；devin/doubaowork 现有 Probe 已是真实网络请求。

**额度**

- 周期刷新任务（`quota-policy-refresh`）每 5 分钟扫描，间隔解析顺序：账号级 `account_maintenance.quota_refresh_minutes` → `ProviderPolicy.QuotaRefreshMinutes` → 全局 `maintenance_quota_minutes`（默认 30，0 关闭）。
- 已耗尽账号（`quota.Exceeded`）不在周期任务里重复抓取，仍由 `refreshStaleQuota` 的 5m…24h 梯子负责；续期成功、FEFO 用后刷新、签到后刷新等入口继续走 `quotaFetchGate` 合并。

**签到**

- 调度语义不变（30s tick、每拍 2 个、2s 抖动、02:05/12:05/21:00 补跑、02:00 日界、15min 宽限），只是搬进任务注册表。
- `checkin_records` 新增 `source` 列（`manual` / `scheduled` / `retry`）；`RecordCheckinSource` 写入，`ListCheckinRecords` 返回，控制台历史显示来源标签。
- 签到状态同步仍是只读对账，不承担隐性心跳，也不写签到成功。

**状态存储**

- 新表 `account_maintenance`：`last_refresh_at`、`refresh_failures`、`last_probe_at`、`probe_failures`、`quota_refresh_minutes`。账号表不新增列。
- 账号视图新增 `maintenance` 字段；控制台账号卡展示续期/探活时间与失败次数。

**仍不做**

- Trae 设备号轮换、WorkBuddy Global 日活链、成长中心扩展奖励：无抓包证据。
- 供应商策略 `quota_refresh_minutes` 与账号级覆盖暂无专门 UI 控件，仅有 API/存储。
