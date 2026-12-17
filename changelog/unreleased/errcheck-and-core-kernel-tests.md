### English

- Ran `errcheck` across the tree and triaged every production finding outside the idiomatic deferred `Close`/`Fprint` patterns: background catalog/quota refreshes and the startup `RefreshAll` now explicitly discard errors already recorded on account health; best-effort response-body drains, read-deadline unblocks, and temp-file cleanup defers mark the ignored errors intentional. No behavior changes.
- Added unit tests for the v2 Spec+Hooks kernel: `internal/core/policy` covers profile selection, transform registration/order/trace, operator-emission rejection and JSON application (100% statement coverage); `internal/providerspec` covers YAML parse/validation, file loading and registry copy/overwrite semantics (88.6%); `internal/core/transport` covers in-memory vs temp-file replay bodies, replay/cleanup and factory proxy construction (75.5%).

### 中文

- 用 `errcheck` 全量扫描并逐条甄别生产代码（惯用法的延迟 `Close`/`Fprint` 除外）：后台目录/额度刷新与启动 `RefreshAll` 显式忽略已记录到账号健康状态的错误；尽力而为的响应体排空、读超时解除阻塞、临时文件清理延迟删除均显式标注，行为不变。
- 为 v2 Spec+Hooks 内核补齐单测：`internal/core/policy` 覆盖 profile 选择、transform 注册/顺序/trace、operator 发射拒绝与 JSON 应用（语句覆盖率 100%）；`internal/providerspec` 覆盖 YAML 解析/校验、文件加载与注册表拷贝/覆盖语义（88.6%）；`internal/core/transport` 覆盖内存/临时文件两种 replay body、重放/清理与工厂代理构造（75.5%）。
