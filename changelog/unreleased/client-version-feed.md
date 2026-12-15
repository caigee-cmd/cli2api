### English

- Added a reusable client-version feed with semantic-version checks, background refresh, environment overrides, and automatic fallback for catalog requests.
- Kimi, WorkBuddy, and OpenCode model catalogs now follow their published npm CLI versions for catalog-only identity headers. If a discovered version fails while the shipped fallback succeeds, that candidate is cooled down and the pinned version is retried; authentication, network, and account-entitlement failures do not mark the release as bad.
- `CMD_CLI_VERSION=latest` (or `auto`) explicitly opts Command Code chat requests into the npm `latest` version; the tested pinned version remains the default because chat generation is protocol-coupled.
- Trae catalog headers support `CLI2API_TRAE_VERSION` and `CLI2API_TRAE_CODE`; QwenWork supports per-region `CLI2API_QWENWORK_CN_VERSION` / `_CODE` and `CLI2API_QWENWORK_GLOBAL_VERSION` / `_CODE`, with UA, signature payload, and version headers using the same override.

### 中文

- 新增通用客户端版本源框架，支持语义化版本比较、后台刷新、环境变量覆盖，以及模型目录失败后的自动回退。
- Kimi、WorkBuddy 和 OpenCode 的模型目录请求头会跟随已发布的 npm CLI 版本；若新版本目录请求失败而内置版本重试成功，该候选版本会进入冷却并回退钉版。鉴权、网络或账号权益异常不会把新版本误判为不可用。
- Command Code 仅在显式设置 `CMD_CLI_VERSION=latest`（或 `auto`）时跟随 npm 最新版；由于聊天生成协议与版本强耦合，默认仍使用经过验证的钉版。
- Trae 目录头支持 `CLI2API_TRAE_VERSION` 和 `CLI2API_TRAE_CODE`；QwenWork 支持按区域设置 `CLI2API_QWENWORK_CN_VERSION` / `_CODE`、`CLI2API_QWENWORK_GLOBAL_VERSION` / `_CODE`，并保证 UA、签名载荷和版本请求头使用同一覆盖值。
