### English

- WorkBuddy now folds the OpenAI `developer` role into `system` before dispatch. The upstream whitelist rejects `developer` with `400 / 11128`, which is why DSH create mode (plugin instructions sent as `developer`) failed while PTC mode worked.

### 中文

- WorkBuddy 出站前把 OpenAI 的 `developer` 角色归一为 `system`。上游白名单不接受 `developer`，会直接返回 `400 / 11128`；DSH 创造模式用 `developer` 下发插件指令，因此创造模式失败、PTC 模式正常的问题由此修复。
