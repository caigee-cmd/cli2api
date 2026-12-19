### English

- `/ready` returns 503 with `reason=maintenance` while a managed update is in progress; `/health` stays 200 so orchestrators drain traffic without restarting the process.
- Stream heartbeat marks headers committed only after `WriteHeader`+`Flush`, closing the TOCTOU window where failover could still switch accounts after an early SSE commit.
- SQLite opens with WAL + `synchronous=NORMAL` on every pooled connection via the DSN.
- Adaptive routing prunes stale latency samples past the sample TTL so cold seats do not keep demoting forever on expired data.

### 中文

- 托管更新进入 Maintenance 时 `/ready` 返回 503（`reason=maintenance`），`/health` 仍为 200，便于编排层排空流量而不误杀进程。
- 流式心跳仅在 `WriteHeader`+`Flush` 之后标记 headers 已提交，避免 early SSE commit 与 failover 之间的竞态窗口。
- SQLite 通过 DSN 在每个连接上启用 WAL 与 `synchronous=NORMAL`。
- Adaptive 路由按样本 TTL 清理过期延迟样本，避免冷座位被过期数据长期降权。
