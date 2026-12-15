### English

- Added a reusable client-version feed with semantic-version checks, background refresh, environment overrides, and automatic fallback for catalog requests.
- Kimi, WorkBuddy, and OpenCode model catalogs now follow their published npm CLI versions for catalog-only identity headers. Chat and signed requests keep the tested constants, so a newer catalog identity cannot change the chat protocol.
- A failed feed read now retries after one minute instead of waiting the full six-hour TTL, and a burst of concurrent catalog requests starts a single feed read.
- A prerelease `latest` tag is ignored instead of being promoted as a stable release, and an explicit `CLI2API_*_VERSION` pin is sent verbatim (including prerelease or build suffixes).
- WorkBuddy compares a discovered catalog against the tested CLI identity once and falls back when the new identity loses a meaningful share of models, because a mixed desktop/CLI identity can answer 200 with fewer models rather than an error.
- Trae catalog requests move `User-Agent` together with `X-Ide-Version`, so upstream never sees a mixed client identity.
- `CMD_CLI_VERSION` still overrides the Command Code chat version header. The anonymous Command model catalog carries no version header, so Command is not part of automatic discovery.
- Trae catalog headers support `CLI2API_TRAE_VERSION` and `CLI2API_TRAE_CODE`; QwenWork supports per-region `CLI2API_QWENWORK_CN_VERSION` / `_CODE` and `CLI2API_QWENWORK_GLOBAL_VERSION` / `_CODE`, with UA, signature payload, and version headers using the same override.

### 中文

- 新增通用客户端版本源框架，支持语义化版本比较、后台刷新、环境变量覆盖，以及模型目录失败后的自动回退。
- Kimi、WorkBuddy 和 OpenCode 的模型目录请求头会跟随已发布的 npm CLI 版本；聊天与签名请求仍使用经过验证的固定常量，新目录身份不会改变聊天协议。
- 版本源读取失败后改为 1 分钟重试，不再等满 6 小时 TTL；并发目录请求只会触发一次版本源读取。
- `latest` 指向预发布版本时会被忽略，不再把预发布当成稳定版提升；显式设置的 `CLI2API_*_VERSION` 会原样发送（保留预发布或构建后缀）。
- WorkBuddy 会把新目录与经过验证的 CLI 身份对比一次；混搭桌面/CLI 身份可能返回 200 但模型明显变少，此时自动回退到固定版本。
- Trae 目录请求会同步更新 `User-Agent` 与 `X-Ide-Version`，避免上游看到混合客户端身份。
- `CMD_CLI_VERSION` 仍可覆盖 Command Code 聊天的版本请求头；Command 的匿名模型目录不携带版本头，因此不参与自动版本发现。
- Trae 目录头支持 `CLI2API_TRAE_VERSION` 和 `CLI2API_TRAE_CODE`；QwenWork 支持按区域设置 `CLI2API_QWENWORK_CN_VERSION` / `_CODE`、`CLI2API_QWENWORK_GLOBAL_VERSION` / `_CODE`，并保证 UA、签名载荷和版本请求头使用同一覆盖值。