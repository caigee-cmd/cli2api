### English

- Custom provider chat/catalog/probe clients always apply the link-local dial guard, including under an operator HTTP proxy (IP-pin CONNECT) and SOCKS (`DialContext` wrap), so a rebinding `base_url` cannot send Authorization to cloud metadata; LAN and loopback remain allowed.

### 中文

- Custom 供应商的 chat/catalog/probe 客户端始终启用链路本地拨号防护，包括运营配置的 HTTP 代理（CONNECT IP 固定）与 SOCKS（包裹 `DialContext`），避免 `base_url` DNS 重绑定把 Authorization 打到云元数据；局域网与回环仍可用。
