### English

- Fail console authentication closed when neither a console key nor a named-key store is configured, preventing a broken bootstrap from exposing `/api` routes.

### 中文

- 当控制台密钥和命名密钥存储都未配置时，控制台认证默认拒绝请求，避免初始化异常导致 `/api` 路由失去保护。
