### English

- Decode GB18030/GBK error and catalog envelopes from Chinese relay endpoints before classifying them, so a valid `GROUP_CLOSED` response is no longer misreported as malformed JSON or as an invalid client request.
- Keep the original bytes when a body is neither UTF-8 nor clean GB18030, preserving the real parse failure instead of a lossy replacement.
- Refresh the console dependency lockfile to the patched `es-toolkit` release, clearing the newly reported high-severity template-injection advisory; embedded console assets were rebuilt and synced.

### 中文

- 在归类中文中转站的错误和目录响应前先解码 GB18030/GBK，避免把合法的 `GROUP_CLOSED` 响应误报成 JSON 格式错误或客户端参数错误。
- 当响应既不是 UTF-8 也不是干净的 GB18030 时保留原始字节，避免有损替换掩盖真实解析失败。
- 控制台依赖锁文件更新到已修复的 `es-toolkit` 版本，清除新报告的高危模板注入公告；内嵌控制台静态资源已重新构建并同步。
