### English

- OpenAI-compatible error responses now report the correct `error.type` (`invalid_request_error`, `authentication_error`, `permission_error`, `rate_limit_error`, `insufficient_quota`, `model_not_found`, or `api_error`) instead of a generic `api_error`, so clients that branch on error type classify quota, auth, and rate-limit failures correctly. The classifier's kind decides first, so its generic `api_error` placeholder never wins; status only supplies the fallback, and a bare 404 no longer claims `model_not_found`. The API-key and console-key middleware envelopes use the same vocabulary, so a missing or wrong key reports `authentication_error` instead of `api_error`.

### 中文

- OpenAI 兼容接口的错误响应现在返回正确的 `error.type`（`invalid_request_error`、`authentication_error`、`permission_error`、`rate_limit_error`、`insufficient_quota`、`model_not_found`、`api_error`），不再统一写成泛化的 `api_error`，客户端可按错误类型正确区分额度不足、鉴权失败和限流。映射先由分类结果的 kind 决定，分类器默认填充的 `api_error` 不再抢先返回；只有 kind 无法判断时才按 HTTP 状态兜底，普通 404 不再被标成 `model_not_found`。API Key 与控制台密钥的中间件错误也改用同一套取值，密钥缺失或错误会报成 `authentication_error`。
