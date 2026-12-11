### English

- Added one-shot lazy catalog refresh: an explicit model miss now refreshes the candidate accounts once, then re-picks, instead of reporting `model_not_available` until the next TTL cycle. Concurrent retries of the same unknown model share a 30-second gate.
- Added account-card coverage status from `/api/models/coverage`: catalog size, dangling aliases, missing enabled models, unknown/empty/stale catalogs, with an alias-gap tooltip. The provider alias editor now warns when an alias target is absent from the provider catalog.
- Added an optional native Anthropic Messages relay: a `custom` account whose upstream speaks Anthropic now forwards the original `/v1/messages` body (cache_control, metadata, server tools, unknown blocks) for both streaming and non-streaming requests. Cross-protocol accounts return `ErrUnsupported` and fall back to the existing translation path.
- Raw chat bodies now get the same tool-name sanitization as the parsed request, including shorthand string `tool_choice`; the response-side reverse map still restores the client's original names.
- Added an optional native chat-completions relay (`providers.NativeChat`) for adapters whose upstream speaks the OpenAI chat wire. `custom` and WorkBuddy now keep the original body (unknown members, item order, tool/reasoning fields) and replace only model/stream plus provider-required normalization. Cross-protocol custom accounts return `ErrUnsupported` and fall back to the existing translation path.
- WorkBuddy native relay preserves `DropSystemPrompt`, reasoning clamping, WAF normalization, and the 401 refresh-token retry.
- Model pool editors now label aggregate entries as logical models and catalog entries separately, so users no longer read every catalog model as a required manual member.
- Simplified the pool candidate scan to one pass over routeMatches, avoiding an intermediate index slice on every pick.

### 中文

- 新增一次性目录懒刷新：显式模型未命中时，先刷新候选账号目录再重选，而不是等到下一个 TTL 周期前一直返回 `model_not_available`；同一未知模型的并发重试共享 30 秒闸门。
- 账号卡片接入 `/api/models/coverage`：显示目录模型数、悬空别名、缺失的 enabled 模型、未知/空/过期目录，并用 tooltip 展示别名缺口；供应商别名编辑器在别名目标不在目录时直接给出警告。
- 新增可选的 Anthropic Messages 原生直通：上游为 Anthropic 协议的 custom 账号，流式与非流式 `/v1/messages` 都保留客户端原始 body（cache_control、metadata、server tools、未知 block），只替换 model/stream 和工具名；跨协议账号返回 `ErrUnsupported` 并回退现有翻译路径。
- 原生 chat body 现在与解析后的请求走同一套工具名清洗，包含字符串形式的 `tool_choice`；响应侧仍按请求内反向映射还原客户端原名。
- 新增可选的 chat-completions 原生直通能力（`providers.NativeChat`）：上游同协议的 adapter 可以保留客户端原始 body（未知字段、消息顺序、工具/推理字段），只替换 model/stream 和必要的上游归一化。custom 与 WorkBuddy 已接入；custom 的 Anthropic/Responses 账号返回 `ErrUnsupported`，自动回退现有翻译路径。
- WorkBuddy 原生直通保留 `DropSystemPrompt`、推理档位收敛、WAF 归一化和 401 刷新令牌重试。
- 模型池编辑器把聚合条目标为“逻辑模型”、普通目录条目标为“目录模型”，避免用户误以为每个目录模型都要手工加成员。
- 选号候选扫描收敛为一次遍历，去掉每次 pick 的中间索引切片。
