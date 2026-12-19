### English

- Custom usage and CodeArts image fetches IP-pin destinations under an explicit HTTP proxy (CONNECT cannot DNS-rebind) and wrap existing SOCKS `DialContext` with dial-time SSRF checks instead of replacing it. Usage scripts also pre-check the initial request host.

### 中文

- 自定义用量与 CodeArts 图片拉取在显式 HTTP 代理下会对目标 IP 固定（CONNECT 无法 DNS 重绑定），并对已有 SOCKS `DialContext` 包裹拨号 SSRF 检查而非替换。用量脚本也会预先校验首次请求主机。
