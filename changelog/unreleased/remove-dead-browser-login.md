### English

- Removed the unused headless-Chromium build path and its scan-to-login QR plumbing. No provider implemented `LoginQRProvider`, so the optional `INSTALL_BROWSER` install only risked adding roughly 450 MB to an image nothing could use. Builds now always produce the browser-free runtime, and the console no longer sends a QR data URL that no client could receive.

### 中文

- 删除未使用的无头 Chromium 构建路径与扫码登录 QR 链路。没有任何 provider 实现 `LoginQRProvider`，可选的 `INSTALL_BROWSER` 只会给镜像白装约 450 MB、却没有代码使用。现在构建始终产出不含浏览器的运行时，控制台也不再返回无人消费的 QR data URL。
