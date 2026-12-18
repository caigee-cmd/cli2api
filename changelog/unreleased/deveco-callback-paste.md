### English

- DevEco Code login on a deployed console now accepts the callback the operator copies from the browser: the `tempToken` / `siteId` / `code` form fields (DevTools Form Data), a "Copy as cURL" block in either the bash or the Windows cmd/PowerShell dialect, or the callback URL. Since the browser's redirect goes to `127.0.0.1` on the operator's own machine, the console's own loopback listener cannot receive it — the account card and the add-account wizard now show the copy-from-DevTools step in bold.

### 中文

- 云端部署时 DevEco Code 登录可以粘贴浏览器里复制出来的回调：`tempToken` / `siteId` / `code` 表单字段（DevTools 的 Form Data）、bash 或 Windows cmd/PowerShell 两种格式的「Copy as cURL」文本，或回调 URL。浏览器跳转的 `127.0.0.1` 是操作者本机的回环地址，控制台的 loopback 监听收不到；账号卡片和添加账号向导现在会把「从开发者工具复制」这一步加粗提示。
