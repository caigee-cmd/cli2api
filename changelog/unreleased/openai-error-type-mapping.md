### English

- OpenAI-compatible error responses now report the correct `error.type` (`invalid_request_error`, `authentication_error`, `permission_error`, `rate_limit_error`, `insufficient_quota`, `model_not_found`, or `api_error`) instead of a generic `api_error`, so clients that branch on error type classify quota, auth, and rate-limit failures correctly.

### 中文

- OpenAI 兼容接口的错误响应现在返回正确的 `error.type`（`invalid_request_error`、`authentication_error`、`permission_error`、`rate_limit_error`、`insufficient_quota`、`model_not_found`、`api_error`），不再统一写成泛化的 `api_error`，客户端可按错误类型正确区分额度不足、鉴权失败和限流。
