### English

- Shared egress HTTP transport now sets `MaxConnsPerHost` (default 128, override with `CLI2API_HTTP_MAX_CONNS_PER_HOST`; `0` = unlimited) so idle pool sizing is paired with an active-connection ceiling per host.

### 中文

- 共享出站 HTTP Transport 增加 `MaxConnsPerHost`（默认 128，可用 `CLI2API_HTTP_MAX_CONNS_PER_HOST` 覆盖；`0` 表示不限制），让空闲连接池与每主机活跃连接上限一并受控。