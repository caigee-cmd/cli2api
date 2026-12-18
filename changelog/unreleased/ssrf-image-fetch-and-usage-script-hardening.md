### English

- Harden client-supplied remote image fetching (CodeArts inlining): only public addresses are dialed, every redirect hop and resolved IP is validated (DNS rebinding is checked at dial time), and non-image responses are rejected; set `CLI2API_IMAGE_FETCH_ALLOW_PRIVATE=1` for LAN/loopback attachment hosts.
- Bound custom usage scripts further: oversized usage responses are rejected instead of truncated, and the goja runtime now caps call-stack depth alongside the existing timeout interrupt.

### 中文

- 加固客户端提交的远程图片抓取（CodeArts 内联）：仅允许拨号公网地址，逐跳校验重定向与解析出的所有 IP（拨号时再次校验以防 DNS rebinding），并拒绝非图片响应；如需访问局域网/回环附件主机可设置 `CLI2API_IMAGE_FETCH_ALLOW_PRIVATE=1`。
- 进一步约束自定义用量脚本：超限的用量响应直接拒绝而非截断，goja 运行时在既有超时中断之外新增调用栈深度上限。