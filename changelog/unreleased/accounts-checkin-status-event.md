### English

- Entering the accounts page no longer replays old check-in outcomes as a fresh banner: the console remembers the last event sequence across route mounts and only a live claim can flash the transient feedback.
- Read-only upstream check-in reconciliation now uses its own `checkin_status` event, so a status sync updates the card without being mistaken for a new check-in or overwriting the last check-in time.

### 中文

- 切换到账号页时不再把历史签到结果重放成新的提示：控制台会跨路由记住最后的事件序号，只有实时发生的签到才会弹出一次性反馈。
- 只读的上游签到状态同步改用独立的 `checkin_status` 事件，状态同步只更新卡片，不会再被当成一次新的签到，也不会覆盖上次签到时间。
