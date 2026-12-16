### English

- DevEco Code login on a deployed console now accepts the callback the operator copies from the browser: the `tempToken` / `siteId` / `code` form fields (DevTools Form Data), a "Copy as cURL" block, or the callback URL. Since the browser's redirect goes to `127.0.0.1` on the operator's own machine, the console's own loopback listener cannot receive it — the account card and the add-account wizard now show prompt text for this path.

### 中文

- 云端部署时 DevEco Code 登录可以粘贴浏览器里复制出来的回调：`tempToken` / `siteId` / `code` 表单字段（DevTools 的 Form Data）、「Copy as cURL」的整段文本，或回调 URL。浏览器跳转的 `127.0.0.1` 是操作者本机的回环地址，控制台的 loopback 监听收不到；账号卡片和添加账号向导现在都会提示这条路径。
