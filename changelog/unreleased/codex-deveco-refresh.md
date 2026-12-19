### English

- Codex refresh reloads before token exchange, merges SIWC/Outer partitions on save so concurrent flights cannot clobber each other, fails the flight when persist fails, and only marks `login_required` on real auth denials (not network errors).
- Devin Eco 401 retries route through `singleFlightRefresh(force)` with peer short-circuit on rotated access/JWT tokens.

### 中文

- Codex 刷新在换票前重载凭证，保存时合并 SIWC/Outer 分区以免并发航班互相覆盖；持久化失败会失败该航班；仅在真实鉴权拒绝时标记 `login_required`（网络错误不标）。
- Deveco 的 401 重试走 `singleFlightRefresh(force)`，并对已轮转的 access/JWT 做对等短路径复用。
