### English

- Ship the gateway and updater with Go 1.26.12 and the current patched HTTP dependencies, removing all vulnerabilities reachable from the production paths.
- Upgrade the worker and console dependency trees to their patched releases, with dependency audits enforced in CI.
- Verify WorkBuddy check-ins against the upstream day flag before reporting success and invalidate the pre-claim balance cache so the card shows the post-check-in credits.
- Reject account-pinned aggregation members whose model is excluded by that account's own model allowlist, preventing logical models from mapping to unusable accounts.

### 中文

- 网关与更新器升级到 Go 1.26.12 和当前已修复的 HTTP 依赖，清除生产路径上所有可达漏洞。
- Worker 与控制台依赖升级到已修复版本，并在 CI 中强制依赖审计。
- WorkBuddy 签到成功后按上游当日状态再次核实，并使签到前的余额缓存失效，账号卡直接显示签到后的真实积分。
- 拒绝账号白名单未启用的账号级聚合成员，避免逻辑模型映射到实际不可用的账号。
