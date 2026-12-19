### English

- SSE heartbeat commit now closes stream failover: once 200 is on the wire, ChatStreamProxy will not start another account. Custom provider `base_url` rejects cloud metadata / link-local targets while still allowing admin LAN gateways, with a dial-time guard against DNS rebinding.

### 中文

- SSE heartbeat 提交后关闭流式 failover：客户端已收到 200 时 ChatStreamProxy 不再换号重试。Custom 的 `base_url` 拒绝云元数据 / 链路本地地址，仍允许管理员局域网网关，并在拨号时防 DNS 重绑定。
