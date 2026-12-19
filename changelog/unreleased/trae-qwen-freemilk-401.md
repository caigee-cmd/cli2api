### English

- Trae, QwenWork, and FreeMilk chat paths retry once after HTTP 401 via `singleFlightRefresh(force)` with peer short-circuit, so a rotatable session is not cooled as `login_required` before refresh is attempted.

### 中文

- Trae、QwenWork、FreeMilk 聊天路径在 HTTP 401 后经 `singleFlightRefresh(force)` 重试一次（含对等短路径），避免可刷新会话在换票前被当成 `login_required` 冷却。
