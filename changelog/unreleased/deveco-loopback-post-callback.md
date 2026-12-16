### English

- DevEco Code browser login now completes when the authorization page returns its callback as an `application/x-www-form-urlencoded` POST form body. Previously only the query string was read, so the `tempToken` / `siteId` / `code` fields were dropped and the login failed with a code mismatch.

### 中文

- DevEco Code 浏览器登录现在能处理授权页以 `application/x-www-form-urlencoded` 表单 POST 提交的回调。此前只读取 query string，`tempToken` / `siteId` / `code` 这些表单字段会被丢掉，登录报 code mismatch。
