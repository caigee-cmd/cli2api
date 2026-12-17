### English

- Adaptive health samples are now scoped per account **and** model, so a flaky model no longer demotes siblings on the same personal account. Account-wide auth/quota failures still demote every model on that account.
- Failover walks gain a wall-clock budget (about 3× stream first-byte, floored at 2 minutes and capped at 5) plus tighter per-kind hop caps for timeouts (4) and unavailable (8), so stacked slow seats cannot hold a client for many minutes.
- Live processes install a personal soft-open circuit at boot (second 429 / brief 5xx opens cooldown; auth and quota still open immediately). Escalated repeat cooldowns get ±12.5% jitter so shared outages do not wake every account together.

### 中文

- 自适应健康样本改为按账号**与**模型分别统计，某一模型抖动不再拖累同账号其他模型；账号级鉴权/额度失败仍会压低该账号全部模型。
- 故障转移增加整次请求的墙钟预算（约 3 倍流式首字节上限，下限 2 分钟、上限 5 分钟），并收紧超时（4 次）与不可用（8 次）的按类型跳转次数，避免多个慢座位把客户端拖到数分钟。
- 线上进程启动时安装个人池 soft-open 熔断（第二次 429 / 短暂 5xx 才冷却；鉴权与额度仍首次即冷却）。同类型重复失败的升级冷却加入 ±12.5% 抖动，避免共享故障同时醒来。
