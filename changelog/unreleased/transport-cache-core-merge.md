### English

- Moved the egress `TransportCache` LRU into `internal/core/transport` (Factory-owned). `internal/proxy` keeps URL parse/dial helpers (`Parse` / `NewTransport` / `Effective`).

### 中文

- 将出站 `TransportCache` LRU 迁入 `internal/core/transport`（由 Factory 持有）。`internal/proxy` 仍负责 URL 解析/拨号辅助（`Parse` / `NewTransport` / `Effective`）。
