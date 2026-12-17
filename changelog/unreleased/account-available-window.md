### English

- Accounts can set a daily **availability window** (`available_start` / `available_end`, HH:mm). Empty means always on; overnight windows are supported. Outside the window the account is skipped for chat, and Retry-After points at the next open time. Timezone and weekday filters are covered in `account-available-schedule.md`.
- Gateway-imposed first-byte / idle / non-stream timeouts still fail over, but no longer invent a cooldown clock — so a local guard does not look like an upstream rate limit and sibling models keep serving.

### 中文

- 账号可设置每日**可用时段**（`available_start` / `available_end`，HH:mm）。留空表示全天可用；支持跨午夜。时段外不参与聊天选号，Retry-After 指向下次开放时间。时区与星期过滤见 `account-available-schedule.md`。
- 网关侧首字节 / 空闲 / 非流式超时仍会故障转移，但不再写入冷却时钟——本地超时不再伪装成上游限流，同账号其他模型可继续服务。
