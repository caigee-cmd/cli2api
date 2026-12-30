### English

- Trae CN chat requests now send a 16-item `available_tool_list` and a 15-digit device id with a 64-hex machine id, so tool calls are no longer rejected as `access_rejected [U002]`.
- Qoder chat now matches desktop 0.6.12 by default (`Cosy-Version` `1.2.2-hotfix.2`, app profile). Set `QD_COSY_PROFILE=cli` to restore the old CLI headers. A `10605` queue now polls the official lease and releases it on give-up (`QD_QUEUE_PROTOCOL=0` disables that).
- WorkBuddy OAuth chat now sends `X-Auth-Method` and `X-Userinfo`. `WORKBUDDY_DEVICE_TOKEN_FILE` supplies `X-Device-Token` ahead of the account token.

### 中文

- Trae CN 聊天请求会带上补齐到 16 项的 `available_tool_list`，以及 15 位数字设备号和 64 位十六进制机器号，带工具的请求不再被 `access_rejected [U002]` 拒绝。
- Qoder 聊天默认对齐桌面端 0.6.12（`Cosy-Version` `1.2.2-hotfix.2`、app 档案）。设置 `QD_COSY_PROFILE=cli` 可回到旧 CLI 请求头。遇到 `10605` 排队会轮询官方租约，放弃时释放；`QD_QUEUE_PROTOCOL=0` 可关闭。
- WorkBuddy OAuth 聊天会发送 `X-Auth-Method` 和 `X-Userinfo`。`WORKBUDDY_DEVICE_TOKEN_FILE` 优先于账号里的 `X-Device-Token`。
