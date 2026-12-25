### English

- Account-level `MaxInFlight` is now the only request concurrency limit. The former global (128), per-API-key (16), and per-provider (32) admission caps no longer reject gateway requests, so a provider can serve bursts larger than 32 concurrent attempts without returning artificial capacity errors.
- Real upstream HTTP 429 responses keep their upstream classification, while account-slot exhaustion is reported as account capacity, making log triage unambiguous.
- The API key editor no longer offers a concurrency field; stored legacy values are ignored at runtime. Account `MaxInFlight` settings (0 = unlimited, positive = per-account cap) remain fully effective and release slots on success, failure, cancellation, or SSE disconnect.

### 中文

- 账号级 `MaxInFlight` 成为唯一的请求并发上限。原先的全局（128）、单 API Key（16）和单 Provider（32）准入上限不再拒绝网关请求，单个 Provider 可以承接超过 32 并发的突发请求，不再产生人为的容量错误。
- 上游真实 HTTP 429 响应保留 upstream 分类，账号槽位耗尽则明确报告为账号容量，日志排障不再混淆两类原因。
- API Key 编辑页不再提供并发字段；历史存量配置在运行时不再生效。账号 `MaxInFlight` 设置（0 = 不限制，正数 = 仅限制该账号）完全保留，并在请求成功、失败、取消或 SSE 断开时正确释放槽位。