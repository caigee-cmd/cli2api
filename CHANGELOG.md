# Changelog

Published user-facing notes for GitHub Releases and the console update page.
Write upcoming notes as bilingual files in `changelog/unreleased/`.

## 0.8.19 - 2026-12-17

### English

- Account availability windows gain **IANA timezone** and **weekday filters** (`available_timezone` / `available_days`). Create wizard, edit modal, and account cards all expose the full schedule.
- Accounts can set a daily **availability window** (`available_start` / `available_end`, HH:mm). Empty means always on; overnight windows are supported. Outside the window the account is skipped for chat, and Retry-After points at the next open time. Timezone and weekday filters are covered in `account-available-schedule.md`.
- Gateway-imposed first-byte / idle / non-stream timeouts still fail over, but no longer invent a cooldown clock — so a local guard does not look like an upstream rate limit and sibling models keep serving.
- Runtime no longer imports the Qoder provider package: child-process worker HOME/spawn, login admin, catalog/quota fallback, and liveness probes go through the provider `WorkerRuntime` seam (`Adapter.Worker`, with a default registration for bare registries). Qoder native-v1 accounts keep the worker path and PAT accounts stay in-process.
- v2 Spec+Hooks identity adapters now declare an explicit `IdentityContract` (`profile_none` for ClientParams-only custom, `typed_builder` with the owning request builder for the rest). Conformance enforces it in both directions: declared identity adapters must be byte-exact identity with no trace, and undeclared adapters must expose at least one TransformID.
- A dispatch group can now be addressed by its console display name as well as its logical model id. A client that sends the dotted display name (for example `deepseek-v4.1-flash`) instead of the hyphenated id advertised by `/v1/models` (`deepseek-v4-1-flash`) now enters the ordered group instead of silently falling through to the unconstrained cross-provider pool under a normal key. The logical id stays authoritative: an exact id that is disabled does not alias to a same-named group, a duplicate display name is ambiguous and is not resolved, and an unknown name keeps the ordinary bare-model route.
- Added resolver coverage for the display-name alias, direct id precedence, ambiguous/disabled/unknown names, and the disabled-id-does-not-alias case.
- Ordered (priority) dispatch groups now use a true two-level selection. Canvas member/seat order strictly defines priority tiers: while an earlier seat still has a ready account the route never jumps to a later seat. Within one wildcard seat/tier, multiple accounts are chosen by each account's own priority (the account-page weight) plus live health — error EMA, TTFB versus peers, and in-flight utilization — using the same adaptive scorer as the global router. Same-tier session affinity is still honored before scoring, and a failed tier still falls through to the next seat through the existing exclude / tier-budget path.
- In-tier scoring deliberately uses the account weight rather than the wildcard member weight. One wildcard seat shares a single member weight across all of its accounts, so keeping the member resolver would give every sibling the same base score and collapse the choice back to account-ID order. Member weights still drive the non-ordered strategies (weighted round-robin / fill-first) unchanged.
- Added pool-level and canvas-seat (`pickSeats`) regression coverage for the contiguous top-tier prefix, never leaving the top tier, account-weight dominance, health preference, same-tier pin precedence, next-tier fallback after exclusion, and sibling-before-next-seat failover. The lazy catalog refresh test now resets the process-global refresh dedupe gate so repeated `go test -count=N` runs stay isolated.
- The seat editor hint now states the weight scope explicitly: in an ordered group an account weight competes only inside its own provider seat/tier and never crosses seats (an earlier low-weight provider still wins over a later high-weight one), while a plain non-aggregated model pool compares account weight globally across all providers. Contrast tests lock both scopes.
- In an Ordered (priority) dispatch group, session affinity and account pins can no longer bypass the canvas seat order. A conversation previously bound to a later seat (for example the final custom-API seat reached during an earlier failover) is now routed back to the highest-priority ready seat whenever an earlier seat still has a ready account; affinity is still honored within the same priority tier so multi-turn provider-side session/prefix caching is preserved. Round-robin, weighted, fill-first, least-busy, FEFO and adaptive strategies keep their existing hot-pin behavior, and plain (non-aggregated) routes are unchanged.
- When a sticky pin is overridden by canvas priority, the executor records a dedicated `priority_preempted` escape reason instead of mislabeling it as an upstream failure; the System page renders the last escape reason in the console language (with the raw code as fallback).
- Added regression coverage at both the pool selection layer (cross-tier pin ignored, same-tier pin kept, fallback when earlier seats are down, round-robin pin preserved, resolver-gated condition) and the executor end-to-end path (bound-to-last-seat session is moved to the first seat, rebound there, and stays sticky on the next turn).
- When failover is off for a dispatch group, routing now strictly locks to the first ordered canvas seat card (and its accounts) during selection; a later seat such as the custom-API seat is never reached, even when the first seat has no ready account. Previously the request-level attempt budget only capped retries after a send failure and did not stop cross-seat selection escape.
- The console editor now states the exact failover semantics (on = walk seats in canvas order and fail over; off = lock the first seat) and shows a prominent warning with a one-click enable action when the global per-model strategy override is off, because the saved Ordered strategy is then ignored in favor of the global routing strategy.
- The aggregation preview sends the live failover switch and attempt budget, reports the effective strategy and first-seat lock state, and marks later seats as locked instead of implying they are reachable.
- Compile-time seat groups are transient (`json:"-"`) and are not persisted; legacy member lists without a canvas document keep their previous routing behavior.
- Codex requests present the official stable CLI identity, `codex_cli_rs/0.178.0`.
- DevEco Code login on a deployed console now accepts the callback the operator copies from the browser: the `tempToken` / `siteId` / `code` form fields (DevTools Form Data), a "Copy as cURL" block in either the bash or the Windows cmd/PowerShell dialect, or the callback URL. Since the browser's redirect goes to `127.0.0.1` on the operator's own machine, the console's own loopback listener cannot receive it — the account card and the add-account wizard now show the copy-from-DevTools step in bold.
- Ran `errcheck` across the tree and triaged every production finding outside the idiomatic deferred `Close`/`Fprint` patterns: background catalog/quota refreshes and the startup `RefreshAll` now explicitly discard errors already recorded on account health; best-effort response-body drains, read-deadline unblocks, and temp-file cleanup defers mark the ignored errors intentional. No behavior changes.
- Added unit tests for the v2 Spec+Hooks kernel: `internal/core/policy` covers profile selection, transform registration/order/trace, operator-emission rejection and JSON application (100% statement coverage); `internal/providerspec` covers YAML parse/validation, file loading and registry copy/overwrite semantics (88.6%); `internal/core/transport` covers in-memory vs temp-file replay bodies, replay/cleanup and factory proxy construction (75.5%).
- Overview cooling countdowns now share the console’s one-second clock instead of starting a private 1s timer on the page.
- Runtime log auto-refresh stops its interval while the tab is hidden, catches up on return, skips overlapping polls, and avoids a re-render when the page fingerprint is unchanged.
- Route-chain live timers tick from a visibility-aware animation frame (~200ms) instead of a fixed 100ms interval, so hidden tabs stop the clock without dulling the in-view progress animation.
- Overview summary no longer rebuilds every account view (or probe credentials) just to show sidebar counts; it uses a SQL COUNT plus a single pool snapshot.
- Account list no longer decodes credentials on every poll; Kiro overage writability is resolved on single-account views (with an AuthType fast-path on the list).
- `/api/live` now joins a thin SQL meta query with one pool `LiveSlots` snapshot instead of rebuilding full account views (no quota JSON / routing tables on the poll path).
- Account list joins store rows with one pool `ConsoleSlots` snapshot (no per-account lock, no Catalog/Models clone) instead of N `ByID` / full `Items()` clones.
- Chat hops and in-process providers (including Qoder/qauth, CodeArts, Devin leftovers) share a larger HTTP keep-alive pool (64 idle conns per host) so concurrent turns stop paying fresh TCP/TLS setup on Go’s default limit of 2.
- Streaming first-byte timeout now defaults to the shared 90s bound when unset, so a hung upstream fails over instead of stalling the client forever.
- Catalog context-window lookups hit the merged memo without cloning the full model list; `Get` keeps one projection clone for the memo and returns the fresh projection to the caller.
- Overview live poll intervals are slightly slower (3s / 1s expanded) now that `/api/live` is cheap enough that the UI no longer needs sub-second hammering for occupancy.
- Pool `clone` reuses immutable Catalog/Models/FreeModels/EnabledModels snapshots (replaced wholesale) instead of copying them on every PickRoute / Items; failover refresh and tier exclusion scan via `ForEach` without cloning.
- Runtime catalog/quota/liveness sweeps and control allow projection use pool `ForEach` (identity-only or allow-row projection) instead of full `Items()` clones; dead accounts skip ByID clones on RefreshAll / worker liveness.
- Native chat JSON restore / model rewrite skip a second `json.Marshal` when no tool name or model alias actually changes.
- Pool `clone` shares immutable `NativeModels` snapshots (MergeNativeModels / RemoveModel replace wholesale / copy-on-write) so PickRoute / Items skip that map copy.
- `RewriteOpenAIChatBody` / `DropSystemPrompt` skip remarsal when the rewrite is a no-op (same bytes); aggregation `ReadyItems` uses `cloneReady` (no cooldown-map deep copy).
- Pool `clone` / PickRoute share cooldown maps (`ModelDownUntil` / backoff / last-kind) as immutable snapshots; MarkClassified / MarkOK / ClearCooldown copy-on-write before mutating.
- Pool `clone` / PickRoute share `ProvenModels` and `Quota` the same way (`rememberProvenModel` / `dropProvenModel` copy-on-write; `MergeQuota` replaces the pointer).
- Anthropic→OpenAI / Responses `response.completed` stream relay no longer invents `finish_reason: "stop"` when upstream omits a terminal reason (prefer omit).
- Native Responses accounting (`ParseResponsesEvent`) no longer invents `FinishReason:"stop"` on `response.completed` (terminal stays true; incomplete/failed still map to length/error).
- Aggregation `ReadyItems` preallocates to pool size so seat scans avoid grow-on-append.
- Removed unused helpers: `qoder.numberField` / `fmtResetTime`, `meta.allowBaseURL` / `decodeImportMap`, `codex.classifiedErrorf`.
- PickRoute builds/sorts reusable candidate index buffers under the pool lock (no per-request `[]Item` alloc; sorts ints instead of full Item values); PreferAccount short-circuits before the scan; region filter/FEFO compact indices in place; least-busy picks without a secondary slice/sort.
- PickRoute match path pre-normalizes Provider/Region filters once and compares against already-canonical Item fields; adaptive / WRR / fill-first / least-busy pick from indices (no `[]Item` materialize).
- Native Anthropic SSE relay skips decode/remarsal unless a sanitized tool name appears in the frame (content deltas stay verbatim; restore reports no-op without remarsal).
- OpenAI chat stream tool-args normalizer skips decode/remarsal unless the frame mentions `tool_calls` / `arguments` or a non-null `finish_reason` (content deltas stay verbatim).
- `/api/live` projects meta + pool slots directly (no intermediate `AccountView`, no RFC3339 format→parse round-trip on every poll); `ListLiveMeta` preallocates.
- Catalog merged memo indexes context windows so `ModelContextWindows` is O(1) after a warm Get.
- Nil HTTP-client fallbacks (executor stream/probe, Qoder adapter/worker, first-byte helper) use a process-wide shared keep-alive client instead of `http.DefaultClient` (2 idle conns/host).
- Native Responses tool-name restore skips remarsal when a flattened name appears only in user content / arguments (no protocol field changed).
- WorkBuddy SSE sanitize skips decode/remarsal unless the frame has empty/null junk, usage, or a duplicate role (clean content deltas stay verbatim).
- Codex/Meta Responses SSE converters skip a full map unmarshal for text/reasoning deltas (plain `delta` string only).
- QwenWork SSE unwrap uses a typed outer envelope (skips `headers` map alloc); CodeArts reuses one payload decode per frame (no double unmarshal); MiniMax Anthropic SSE text/thinking deltas take a typed plain delta (no full map unmarshal).
- MarkClassified / MarkOK / ClearCooldown observer snapshots drop Catalog/Models/Quota/ProvenModels so dirty-set entries do not pin those headers until SQLite drain.
- DevEco context-overflow SSE/body rewrite skips full map unmarshal unless the frame mentions overflow markers (`OverLimitRequestBody` / known phrases).
- Probe `RoutableItems` uses `cloneProbe` (drops Catalog/Quota/cooldown maps; keeps model-id maps) instead of a full Item snapshot; a detached list is still required because probes retain accounts across upstream I/O.
- OpenCode Responses SSE text/reasoning deltas skip a full map unmarshal (typed plain `delta`, same gate as Codex/Meta).
- OpenCode Anthropic SSE text/thinking deltas skip a full map unmarshal (typed plain delta, same gate as MiniMax).
- Zhipu / FreeMilk chat SSE aggregators use a smaller typed decode for content/reasoning deltas (skip tool/usage/finish frames).
- DoubaoWork `CHUNK_DELTA` frames take a typed plain `text` decode (skip full map unmarshal on the hot content path).
- FreeMilk chat body uses typed `SanitizeChatMessages` + one marshal (drops the Marshal→[]any→Sanitize→Marshal round-trip); Zhipu / Kimi / OpenCode chat builders sanitize gateway `tool_result_*` before wire so those internal fields never leak upstream.
- Shared OpenAI chat wire (`BuildUpstreamBody`) and Zhipu / OpenCode chat bodies build a typed wire struct once (drop Marshal→map→Marshal). Unexported test-only `workbuddy.expandImport` and unexported in-package `kimi.localCredentialPaths`.
- Kimi chat body uses a typed wire + one marshal (thinking / tool-id / temperature on typed path); DevEco builds the mutation map from wire fields without Marshal→map. Doc-only `anthropicToChatRequestDrops` / `anthropicToOpenAIStreamDrops` unexported.
- Trae chat rebuilds a wire map from typed `SanitizeChatMessages` (no Marshal→map) and mutates via `prepareBodyObj` in place (one final marshal; `PrepareBody` []byte stays for adapters). Solo message/tool reshape stays map-based after that wire map. `mapAnthropicStopToOpenAI` unexported; `MapOpenAIFinishToAnthropic` stays for gateway.
- WorkBuddy chat rebuilds a wire map from typed `SanitizeChatMessages` (no Marshal→map) and mutates via `prepareBodyObj` in place (one final marshal; `PrepareBody` []byte stays for adapters/tests). Raw chat paths mutate the decoded map once the same way.
- Kimi / custom chat SSE aggregators use a smaller typed decode for content/reasoning deltas (skip tool/usage/finish/error frames), matching Zhipu / FreeMilk.
- `/api/overview` joins thin SQL meta with one pool `ConsoleSlots` snapshot (plus `Counts` for worker headcounts) instead of rebuilding full account views; FE still loads detail via `/api/accounts`.
- Command NDJSON rewrite uses a typed content/reasoning delta gate (skip full `generateEvent` decode on clean text/reasoning lines).
- Trae Solo non-stream Aggregate folds into a typed `soloAggregate` (no OpenAI-shaped map → Marshal → Unmarshal into ChatOutcome); stream chunks use typed OpenAI wire structs.
- Probe auth / native model maps are provider-neutral (`providers.IsAuthFailure`, `providers.NativeModelMap`) so runtime no longer needs qoder helpers for those paths.
- Kiro OpenAI chat SSE emit uses typed chunk / delta / tool_call structs (no per-delta map builds); empty `finish_reason` is omitted rather than null.
- Runtime `refreshOne` prefers Adapter.Prober for Prober-backed child-process accounts (legacy Qoder workers included); check-in force quota uses a `forcedQuotaSnapshotter` interface instead of `*qoder.Client`.
- WorkBuddy SSE Aggregate folds into a typed `chatAggregate` (no OpenAI-shaped map → Marshal → Unmarshal into ChatOutcome).
- Meta / Codex Responses→Chat SSE emit uses typed chunk / delta / tool_call / usage structs (no per-delta map builds).
- Provider-neutral `TransportError` / `HTTPStatusError` / `WorkerLiveness`; Qoder implements `WorkerAlive` so runtime liveness prefers the Adapter over a direct WorkerClient hop.
- Chat pass-through: stop inventing context windows, Max mode, and default reasoning from catalog/console; Drop system prompt now defaults off; WorkBuddy `cache_retention` is opt-in via `CLI2API_WORKBUDDY_CACHE_RETENTION` (LogInvent `compat_env` when filled); Qoder Direct/qauth honor account and global HTTP proxies.
- FreeMilk / MiniMax toggle / DoubaoWork / Devin / QwenWork no longer invent reasoning or max-token defaults when the client omits them (onlyReasoning locks and protocol-required `max_input_tokens` stay annotated).
- Qoder catalog `is_reasoning`, WorkBuddy/Kiro invented `summary`/`verbosity`, and DevEco unconditional `enable_thinking` are pass-through now; protocol-required max fills log invent.
- Codex no longer invents `parallel_tool_calls=true` when the client omits it (lite still forces `false`).
- Codex merges protocol-required `include` into the client list instead of replacing it; DoubaoWork no longer invents `parallel_tool_calls=true` on omit.
- CodeArts omits `tool_stream` without tools and skips empty `prompt_cache_key`/`chat_id`; QwenWork no longer invents `is_reasoning:false` / `is_vl:true` on omit (client intent and known catalog Images only).
- FreeMilk and the structured OpenAI translate path no longer invent `stream_options.include_usage` when the client omits it (raw OpenAI rewrite still preserves a client-supplied object).
- Meta unknown-model caps match known Muse (`CanDisableThinking`) so omit no longer invents catalog `high`; Zhipu strips JSON nulls and gateway-only fields (`is_reasoning` / `max_input_tokens` / …) on the OpenAI chat wire.
- OpenCode no longer invents Anthropic `tool_choice: {type:"auto", disable_parallel_tool_use:true}` when the client omits `tool_choice` (parallel=false only attaches when a choice is present); Kiro no longer invents tool_choice `"auto"` on omit/unknown.
- OpenAI-compat native prep omits JSON null sampling members and gateway-only keys (`is_reasoning` / `max_input_tokens` / …); custom Responses DropSystem omits `instructions` instead of inventing `""`; Command no longer invents tool-result `toolName:"unknown"`.
- Executor/gateway no longer invent OpenAI `finish_reason:"stop"`, usage `source:"estimate"`, or an empty Anthropic text block / `end_turn` when upstream omits them (tool_calls still derived from present tool payloads).
- Custom OpenAI SSE aggregate / JSON→SSE rewrite no longer invent `finish_reason:"stop"` when upstream omits it (tool_calls still derived from present tool payloads).
- Translate + MiniMax Anthropic paths no longer invent `tool_choice: {type:"auto", disable_parallel_tool_use:true}` when the client omits `tool_choice` (parallel=false only attaches when a choice is present); CodeArts no longer invents `tool_choice:"auto"` when tools are present but choice is omitted.
- DoubaoWork splits omit vs explicit `tool_choice=auto` (omit invents neither payload nor prompt clause); Codex deletes JSON-null `instructions` instead of inventing `""`; Qoder omits base `is_vl` and LogInvents empty-model→`auto`.
- WorkBuddy leading-system placeholder and Codex forced `store:false` LogInvent as `protocol_required`; CodeArts `tool_stream=true` with tools is a silent protocol fill on the rebuilt body (no per-request invent).
- Codex chat/native builders omit empty `instructions`; non-ChatGPT still invents `""` with LogInvent (`protocol_required`); Meta DropSystem omits `instructions` like custom.
- Command empty `system:""` LogInvent as `protocol_required`; Kimi forced `stream` / `stream_options.include_usage` omit fills silently (explicit non-true `include_usage` logs `protocol_override`).
- Forced `stream=true` no longer LogInvents on client omit (silent protocol fill via shared `policy.ForceStreamTrue` / `ForceStreamTrueRaw`); only explicit `stream:false` → true logs `protocol_override` (WorkBuddy/Trae/Meta/custom/Codex). ChatRequest-rebuild paths stay silent. CodeArts `tool_stream`, Command envelope scaffolding, and Trae `function` scene avoid per-request invent spam.
- WorkBuddy/Trae no longer invent `tool_choice:"auto"` for a nameless forced function choice (field omitted); Meta omits null/empty/`name:""` tool_choice and maps `{"type":"auto"}` to the string form instead of inventing JSON null.
- Translate / OpenCode / MiniMax drop nameless tool_calls / tool_use instead of inventing name `"tool"`; QwenWork omits empty `tools:[]` when the client omitted tools, sent `[]`, or chose `tool_choice:none`.
- Translate / OpenCode / MiniMax drop id-less tool_result / function_call_output instead of inventing id `"tool"`; DevEco omits nameless or unknown forced `tool_choice` instead of inventing `"auto"` (tools stay un-narrowed).
- CodeArts / Qoder (adapter + direct) / QwenWork no longer invent `finish_reason:"stop"` or usage `source:"estimate"`/`"upstream"` when upstream omits them (tool_calls still derived from present tool payloads).
- CodeArts omits malformed present `tool_choice` (unknown string/object, nameless forced function) instead of inventing `"auto"`; explicit `"auto"` / `{"type":"auto"}` still pass through.
- OpenCode / MiniMax no longer invent `finish_reason:"stop"` when upstream omits it (tool_calls still derived from present tool payloads).
- Zhipu SSE aggregate and Command finish normalize no longer invent `finish_reason:"stop"` when upstream omits it (tool_calls still derived from present tool payloads).
- Kimi SSE aggregate no longer invents `finish_reason:"stop"` when upstream omits it (tool_calls still derived from present tool payloads).
- DoubaoWork no longer invents `finish_reason:"stop"` or estimated usage when Doubao's stream omits them (tool_calls still derived from present tool payloads).
- Qoder / QwenWork truncated-stream salvage no longer invents `finish_reason:"stop"` when upstream never sent a finish (tool_calls still derived from present tool payloads).
- Kiro no longer invents usage `source:"estimate"` when filling local token counts (stated upstream counts with credits still report `source:"provider"`).
- WorkBuddy Aggregate no longer invents `id` / `created` when upstream omitted them; outcome only sets usage `source:"upstream"` when a usage object was present.
- Trae / Command / Codex / Meta no longer invent usage `source:"upstream"` when upstream omitted usage (matching WorkBuddy/Kiro).
- OpenCode / MiniMax / custom no longer invent usage `source:"upstream"` when upstream omitted usage (matching Trae/WorkBuddy).
- Devin no longer invents usage `source:"upstream"` when Connect omitted a usage frame (matching Trae/WorkBuddy/Command).
- Codex `store:false` / lite `parallel_tool_calls:false`: omit logs `protocol_required`; explicit conflicting client values log `protocol_override`; already-correct `false` stays silent.
- MiniMax / OpenCode / translate invalid `max_tokens` (≤0 / bad JSON) log `protocol_override` instead of `protocol_required` (omit still `protocol_required`).
- Command drops id-less tool_result; Kiro omits nameless forced `tool_choice`; MiniMax stream drops nameless tool_use. `response.incomplete`→Chat `finish_reason:"length"` stays an intentional Responses↔Chat semantic map (documented).
- Reliability routing now separates Retry / Cool / account-vs-model scope: peer hops use a per-kind budget, soft-open circuits are opt-in, and rate-limit cools stay model-scoped by default.
- System settings keep the global account routing strategy (including least-busy). Dispatch groups add a strategy-override switch: off inherits that global strategy for every aggregated model; on uses each group's saved strategy only for aggregated models.
- Aggregate strategy options align with the global router plus priority order, and PickRoute / seat ordering must follow the effective strategy strictly.
- System settings now expose **soft-open circuit**, **peer-hop retry budgets**, and the **wall-clock failover cap**, persisted as `reliability_settings` and applied on boot / PATCH.
- Routing tab shows live **adaptive EMA samples** and soft-open counters (`routing_health`) so operators can see which seats the adaptive scorer is learning.
- Add **Adaptive** account routing (`adaptive`): scores recent errors, first-byte latency, and in-flight load, then weighted-random picks with a small exploration share so recovering accounts keep getting probed. Available as the global strategy and as a per-model aggregation strategy when override is on.
- Hard-cut account routing to four global strategies: balanced (`weighted-round-robin`), least-busy, primary (`fill-first`), and FEFO. Aggregation models keep ordered (`priority`) as a fifth option when strategy override is on.
- Removed `least-quota-first` and `most-quota-first`. On boot, stored global and aggregation values migrate to FEFO; `round-robin` migrates to balanced. PATCH rejects the old names.
- Console copy separates account **weight** from member **order**, so primary/balanced are no longer described as “priority” in the confusing sense.
- Adaptive health samples are now scoped per account **and** model, so a flaky model no longer demotes siblings on the same personal account. Account-wide auth/quota failures still demote every model on that account.
- Failover walks gain a wall-clock budget (about 3× stream first-byte, floored at 2 minutes and capped at 5) plus tighter per-kind hop caps for timeouts (4) and unavailable (8), so stacked slow seats cannot hold a client for many minutes.
- Live processes install a personal soft-open circuit at boot (second 429 / brief 5xx opens cooldown; auth and quota still open immediately). Escalated repeat cooldowns get ±12.5% jitter so shared outages do not wake every account together.
- Swept the tree with staticcheck 2026.2.2 and cleared all findings: removed two dead assignments (the unused `toolBlocks` map value in the OpenAI-compatible stream translator and the campaign-list result overwritten on the Qoder check-in retry), passed a real context instead of `nil` to the request-context cancellation check, split test assertions that called stateful `Acquire`/`Consume` twice in one boolean expression, and applied the style fixes (unconditional `TrimSuffix`/`TrimPrefix`, lowercase error strings, HTTP status constants, struct-to-struct conversion).
- Documented the remaining SA1019 deprecations as intentional protocol compatibility: raw EC coordinates for the CodeArts DPoP JWK and RSA PKCS#1 v1.5 encryption for the Qoder/QwenWork auth payloads, which the upstream endpoints require.
- Ran `go mod tidy` so `gopkg.in/yaml.v3` is recorded as a direct dependency; `go mod tidy -diff` is clean.
- Start the v2 Spec+Hooks kernel: Provider Spec YAML for all adapters, shared conformance C1–C8 (fixture mode), engine switches (`CLI2API_ENGINE` / per-provider / PCT), and Custom `provider-spec-v1` dual-read with light save checks.
- Zhipu Spec+Hooks `PrepareBody` is no longer identity: force SSE, sanitize gateway `tool_result_*`, and rewrite `developer`→`system`, with legacy/shadow/v2 engine parity.
- Kimi / FreeMilk / OpenCode / OpenAI-compat Spec+Hooks `PrepareBody` likewise leave identity: force SSE (Kimi also forces `stream_options.include_usage`), sanitize wire fields, and rewrite `developer`→`system` where required.

### 中文

- 账号可用时段支持 **IANA 时区**与 **星期过滤**（`available_timezone` / `available_days`）。创建向导、编辑弹窗与账号卡片均贯通完整日程。
- 账号可设置每日**可用时段**（`available_start` / `available_end`，HH:mm）。留空表示全天可用；支持跨午夜。时段外不参与聊天选号，Retry-After 指向下次开放时间。时区与星期过滤见 `account-available-schedule.md`。
- 网关侧首字节 / 空闲 / 非流式超时仍会故障转移，但不再写入冷却时钟——本地超时不再伪装成上游限流，同账号其他模型可继续服务。
- runtime 不再 import Qoder provider 包：子进程 worker 的 HOME/spawn、登录 admin、catalog/quota 兜底与存活探测统一走 provider `WorkerRuntime` seam（`Adapter.Worker`，裸注册表走默认注册）。Qoder native-v1 账号继续走 worker，PAT 账号保持进程内运行。
- v2 Spec+Hooks 身份适配器现在显式声明 `IdentityContract`（仅 ClientParams 的 custom 为 `profile_none`，其余为 `typed_builder` 并注明所属请求 builder）。conformance 双向守卫：声明 identity 的必须逐字节原样返回且无 trace，未声明的必须至少暴露一个 TransformID。
- 调度组现在既可用逻辑模型 ID 调用，也可用控制台展示名调用。客户端若发送点号展示名（例如 `deepseek-v4.1-flash`）而非 `/v1/models` 公布的连字符 ID（`deepseek-v4-1-flash`），现在会正确进入有序调度组，而不是在普通密钥下静默落入不受优先级约束的跨供应商全局池。逻辑 ID 始终优先：被禁用的精确 ID 不会回退到同名组，重复展示名因歧义不予解析，未知名称仍走普通裸模型路由。
- 新增解析器测试，覆盖展示名别名、ID 直接优先、重名/禁用/未知名称，以及“禁用的精确 ID 不回退到同名别名”。
- 有序（priority）调度组现在是真正的两级选路。画布成员/座位顺序严格决定优先级层：只要前一个座位仍有就绪账号，就绝不会跳到后面的座位；同一通配座位/优先级层内的多个账号，则按各账号自身的优先级（账号页权重）叠加实时健康（错误 EMA、相对同侪的 TTFB、在途负载）选择，复用全局路由同款自适应评分。同层会话粘性仍优先于评分；某一层失败后仍沿既有的 exclude / tier-budget 机制降级到下一座位。
- 层内评分刻意使用账号权重而非通配成员权重：一个通配座位的所有账号共享同一个成员权重，若继续使用成员解析器，会让所有兄弟账号的基础分相同、选择退化为按账号 ID 排序。成员权重仍照常驱动非有序策略（加权轮询 / 主号优先），不受影响。
- 新增选路层与画布座位（`pickSeats`）回归测试，覆盖最高层连续前缀、绝不跨层、账号权重主导、健康偏好、同层粘性优先、排除后降级到下一层、同座位兄弟账号先于下一座位故障转移；懒加载目录刷新测试也会重置进程级刷新去重 gate，使 `go test -count=N` 重复运行彼此隔离。
- 座位编辑提示现在明确写出权重作用域：有序调度组内账号权重只在所属供应商座位/层内竞争、不跨座位（前面的低权重供应商仍优先于后面的高权重供应商），而不走调度组的普通模型池会跨所有供应商在同一池内统一比较账号权重；新增对照测试锁定这两种作用域。
- 有序（priority）调度组中，会话粘性与账号指定不再能绕过画布座位顺序。此前因某次故障转移被粘到后面座位（例如最后一个自定义 API 座位）的会话，只要更靠前的座位仍有就绪账号，现在会被强制选回最高优先级的就绪座位；同一优先级层内仍保留粘性，以维持多轮对话在供应商侧的会话/前缀缓存。轮询、加权、主号优先、最少忙碌、FEFO、自适应等策略保持原有热钉行为，普通（非聚合）路由不受影响。
- 当粘性绑定被画布顺序覆盖时，执行器会记录专门的 `priority_preempted` 逃逸原因，而不是误标为上游故障；系统页会用控制台语言展示最近一次逃逸原因（未知原因回退显示原始代码）。
- 新增选路层与执行器端到端回归测试：跨层粘性被忽略、同层粘性保留、前座全部不可用时正常兜底、轮询热钉不变、resolver 门控条件，以及“粘在末座的会话被改选首座、重绑并在下一轮保持粘性”的完整链路。
- 调度组关闭故障转移时，选路阶段现在严格锁定画布排序后的第一个座位卡片（及其账号）；即使首座没有就绪账号，也不会逃逸到后面的座位（例如自定义 API 座位）。此前请求级尝试次数只限制请求发出失败后的重试，管不住选路期的跨座位跳转。
- 控制台编辑器现在明确说明故障转移的确切语义（开启＝按画布顺序跨座位兜底；关闭＝锁定首座），并在全局「按模型覆盖策略」关闭时显示醒目警告与一键开启按钮——因为此时保存的「有序」会被忽略，实际跟随全局路由策略。
- 调度组预览会携带当前故障转移开关与尝试次数，返回实际生效策略与首座锁定状态，并把后续座位标记为已锁定，而不是暗示它们仍可被尝试。
- 编译期座位分组为瞬态字段（`json:"-"`），不写入数据库；没有画布文档的旧版成员列表保持原有路由行为。
- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.178.0`。
- 云端部署时 DevEco Code 登录可以粘贴浏览器里复制出来的回调：`tempToken` / `siteId` / `code` 表单字段（DevTools 的 Form Data）、bash 或 Windows cmd/PowerShell 两种格式的「Copy as cURL」文本，或回调 URL。浏览器跳转的 `127.0.0.1` 是操作者本机的回环地址，控制台的 loopback 监听收不到；账号卡片和添加账号向导现在会把「从开发者工具复制」这一步加粗提示。
- 用 `errcheck` 全量扫描并逐条甄别生产代码（惯用法的延迟 `Close`/`Fprint` 除外）：后台目录/额度刷新与启动 `RefreshAll` 显式忽略已记录到账号健康状态的错误；尽力而为的响应体排空、读超时解除阻塞、临时文件清理延迟删除均显式标注，行为不变。
- 为 v2 Spec+Hooks 内核补齐单测：`internal/core/policy` 覆盖 profile 选择、transform 注册/顺序/trace、operator 发射拒绝与 JSON 应用（语句覆盖率 100%）；`internal/providerspec` 覆盖 YAML 解析/校验、文件加载与注册表拷贝/覆盖语义（88.6%）；`internal/core/transport` 覆盖内存/临时文件两种 replay body、重放/清理与工厂代理构造（75.5%）。
- 概览冷却倒计时改为共用控制台的一秒时钟，不再在页面上单独起 1 秒定时器。
- 运行时日志自动刷新在标签页隐藏时停掉定时器，回到前台再补一次，并避免重叠请求与页面指纹未变时的无重渲染。
- 路由链实时计时改为仅在可见时用动画帧驱动（约 200ms），隐藏标签页不再空转，前台进度动画仍保持流畅。
- 概览摘要不再为侧栏计数重建全部账号视图（或探测凭证），改为 SQL COUNT 加一次 pool 快照。
- 账号列表轮询不再每次解码凭证；Kiro 超额可写性改在单账号视图解析（列表仅用 AuthType 快路径）。
- `/api/live` 改为轻量 SQL 元数据 + 一次 pool `LiveSlots` 快照，不再为轮询重建完整账号视图（不再读 quota JSON / 路由表）。
- 账号列表改为 store 行 + 一次 pool `ConsoleSlots` 快照（不再 N 次加锁 / 不再克隆 Catalog/Models），替代 `ByID` 与完整 `Items()`。
- Chat 与进程内供应商（含 Qoder/qauth、CodeArts、Devin 剩余路径）共用更大的 HTTP 连接池（每 host 64 条空闲连接），避免 Go 默认每 host 仅 2 条导致并发反复建连。
- 流式首字节超时在未配置环境变量时回落到共享的 90 秒上限，挂起的上游会失败转移而不是一直卡住客户端。
- Catalog 上下文窗口查询直接读合并 memo，不再为查一个窗口克隆整表；`Get` 只为 memo 克隆一份投影，调用方拿到新建投影本身。
- 概览实时轮询略放慢（3s / 展开 1s）：`/api/live` 已足够轻，UI 不必再为占用数亚秒级狂打。
- Pool `clone` 复用不可变 Catalog/Models/FreeModels/EnabledModels 快照（整表替换），PickRoute / Items 不再每次拷贝；failover 刷新与 tier 排除改为 `ForEach` 扫描，不再整表克隆。
- Runtime 目录/额度/存活扫描与 control allow 投影改为 pool `ForEach`（只取身份字段或 allow 行），不再整表 `Items()` 克隆；RefreshAll / worker 存活对 dead 账号跳过 ByID 克隆。
- Native chat JSON 在工具名或 model 别名未变更时跳过第二次 `json.Marshal`。
- Pool `clone` 复用不可变 `NativeModels` 快照（MergeNativeModels / RemoveModel 整表替换或 copy-on-write），PickRoute / Items 不再拷贝该 map。
- `RewriteOpenAIChatBody` / `DropSystemPrompt` 在改写无变化时跳过重序列化；聚合 `ReadyItems` 使用 `cloneReady`（不深拷贝冷却 map）。
- Pool `clone` / PickRoute 复用不可变冷却 map 快照；MarkClassified / MarkOK / ClearCooldown 在写入前 copy-on-write。
- Pool `clone` / PickRoute 同样复用 `ProvenModels` / `Quota`（`rememberProvenModel` / `dropProvenModel` copy-on-write；`MergeQuota` 整指针替换）。
- Anthropic→OpenAI / Responses `response.completed` 流式转发在上游未给出终止原因时不再发明 `finish_reason: "stop"`（优先省略）。
- Native Responses 记账（`ParseResponsesEvent`）在 `response.completed` 上不再发明 `FinishReason:"stop"`（仍标记 Terminal；incomplete/failed 仍映射为 length/error）。
- 聚合 `ReadyItems` 按 pool 大小预分配，座位扫描避免反复 grow。
- 删除未使用辅助函数：`qoder.numberField` / `fmtResetTime`、`meta.allowBaseURL` / `decodeImportMap`、`codex.classifiedErrorf`。
- PickRoute 在 pool 锁下复用候选 index 缓冲（不再每次分配 `[]Item`；排序 int 而非整份 Item）；PreferAccount 先短路；region / FEFO 原地压缩 index；least-busy 不再二次切片/排序。
- PickRoute 匹配路径对 Provider/Region 过滤条件只规范化一次，并与已规范的 Item 字段直接比较；adaptive / WRR / fill-first / least-busy 直接走 index（不再物化 `[]Item`）。
- Native Anthropic SSE 转发仅在帧里出现已消毒工具名时才 decode/重序列化（内容 delta 保持原文；restore 无变化时不 remarsal）。
- OpenAI chat 流式 tool-args 归一化仅在帧含 `tool_calls` / `arguments` 或非 null `finish_reason` 时才 decode/重序列化（内容 delta 保持原文）。
- `/api/live` 直接用 meta + pool slot 投影（不再经中间 `AccountView`，也不再每轮 RFC3339 格式化再解析）；`ListLiveMeta` 预分配。
- Catalog 合并 memo 为上下文窗口建索引，暖缓存后 `ModelContextWindows` 为 O(1)。
- 空 HTTP client 回退（executor stream/probe、Qoder adapter/worker、首字节 helper）改用进程级共享 keep-alive 客户端，不再走 `http.DefaultClient`（每 host 仅 2 条空闲连接）。
- Native Responses 工具名还原在扁平名仅出现于用户内容/arguments（协议字段未改）时跳过重序列化。
- WorkBuddy SSE 清洗仅在帧含空/null 垃圾字段、usage 或重复 role 时才 decode/重序列化（干净内容 delta 保持原文）。
- Codex/Meta Responses SSE 转换对 text/reasoning delta 跳过整表 map 反序列化（只读 plain `delta` 字符串）。
- QwenWork SSE unwrap 用 typed 外层信封（跳过 `headers` map 分配）；CodeArts 每帧只解码一次 payload（不再二次反序列化）；MiniMax Anthropic SSE text/thinking delta 走 typed plain delta（跳过整表 map）。
- MarkClassified / MarkOK / ClearCooldown 的 observer 快照丢弃 Catalog/Models/Quota/ProvenModels，避免 dirty-set 在 SQLite 落盘前钉住这些大头。
- DevEco 上下文溢出 SSE/body 改写仅在帧含溢出标记（`OverLimitRequestBody` / 已知短语）时才整表 map 反序列化。
- Probe `RoutableItems` 改用 `cloneProbe`（丢弃 Catalog/Quota/冷却 map，保留 model-id 映射），不再整份 Item 快照；仍需脱离列表，因为探测会在上游 I/O 期间持有账号。
- OpenCode Responses SSE text/reasoning delta 跳过整表 map 反序列化（typed plain `delta`，与 Codex/Meta 同门闩）。
- OpenCode Anthropic SSE text/thinking delta 跳过整表 map 反序列化（typed plain delta，与 MiniMax 同门闩）。
- Zhipu / FreeMilk chat SSE 聚合对 content/reasoning delta 走更小 typed 解码（跳过 tool/usage/finish 帧）。
- DoubaoWork `CHUNK_DELTA` 帧走 typed plain `text` 解码（热路径内容增量跳过整表 map）。
- FreeMilk chat body 改用 typed `SanitizeChatMessages` + 一次序列化（去掉 Marshal→[]any→Sanitize→Marshal 往返）；Zhipu / Kimi / OpenCode chat 构建在出线前清洗网关 `tool_result_*`，避免内部字段泄漏到上游。
- 共享 OpenAI chat 出线（`BuildUpstreamBody`）与 Zhipu / OpenCode chat body 改为 typed wire 一次序列化（去掉 Marshal→map→Marshal）。下沉仅测试用的 `workbuddy.expandImport` 与包内未导出的 `kimi.localCredentialPaths`。
- Kimi chat body 改为 typed wire 一次序列化（thinking / tool-id / temperature 走 typed）；DevEco 从 wire 字段直接建 mutation map（去掉 Marshal→map）。文档表 `anthropicToChatRequestDrops` / `anthropicToOpenAIStreamDrops` 下沉为包内。
- Trae chat 从 typed `SanitizeChatMessages` 直接建 wire map（去掉 Marshal→map），并在原地走 `prepareBodyObj`（最终一次序列化；`PrepareBody` []byte 留给适配器）。Solo 消息/工具整形在该 wire map 之后仍走 map。`mapAnthropicStopToOpenAI` 下沉为包内；`MapOpenAIFinishToAnthropic` 仍给 gateway 用。
- WorkBuddy chat 从 typed `SanitizeChatMessages` 直接建 wire map（去掉 Marshal→map），并在原地走 `prepareBodyObj`（最终一次序列化；`PrepareBody` []byte 留给适配器/测试）。Raw chat 路径同样对已解码 map 原地改写一次。
- Kimi / custom chat SSE 聚合对 content/reasoning delta 走更小 typed 解码（跳过 tool/usage/finish/error 帧），与 Zhipu / FreeMilk 同门闩。
- `/api/overview` 改为轻量 SQL 元数据 + 一次 pool `ConsoleSlots` 快照（worker 计数走 `Counts`），不再重建完整账号视图；详情仍由 `/api/accounts` 提供。
- Command NDJSON 改写对 content/reasoning delta 走 typed 门闩（干净 text/reasoning 行跳过完整 `generateEvent` 解码）。
- Trae Solo 非流式 Aggregate 改为 typed `soloAggregate`（去掉 OpenAI 形 map → Marshal → Unmarshal 进 ChatOutcome）；流式 chunk 用 typed OpenAI wire。
- Probe 鉴权判定与 native model map 下沉到 `providers.IsAuthFailure` / `providers.NativeModelMap`，runtime 这两处不再依赖 qoder helpers。
- Kiro OpenAI chat SSE 发射改为 typed chunk / delta / tool_call（不再每帧建 map）；空 `finish_reason` 省略而非写 null。
- Runtime `refreshOne` 对有 Prober 的 child-process 账号优先走 Adapter.Prober（含 legacy Qoder worker）；签到强制刷额度改用 `forcedQuotaSnapshotter` 接口，不再断言 `*qoder.Client`。
- WorkBuddy SSE Aggregate 改为 typed `chatAggregate`（去掉 OpenAI 形 map → Marshal → Unmarshal 进 ChatOutcome）。
- Meta / Codex Responses→Chat SSE 发射改为 typed chunk / delta / tool_call / usage（不再每帧建 map）。
- 供应商中立的 `TransportError` / `HTTPStatusError` / `WorkerLiveness`；Qoder 实现 `WorkerAlive`，runtime 存活探测优先走 Adapter 而非直接 WorkerClient。
- 聊天透传：不再用目录/控制台发明上下文窗口、Max 与默认推理强度；丢弃系统提示词默认关闭；WorkBuddy `cache_retention` 由 `CLI2API_WORKBUDDY_CACHE_RETENTION` 可选开启（填充时 LogInvent `compat_env`）；Qoder Direct/qauth 走账号与全局 HTTP 代理。
- FreeMilk / MiniMax 开关模型 / DoubaoWork / Devin / QwenWork 在客户端省略时不再发明推理或 max token 默认值（onlyReasoning 锁定与协议必填 `max_input_tokens` 仍保留并打点）。
- Qoder 目录 `is_reasoning`、WorkBuddy/Kiro 发明的 `summary`/`verbosity`、DevEco 无条件 `enable_thinking` 改为透传；协议必填 max 仍填充并打 invent 点。
- Codex 在客户端省略时不再发明 `parallel_tool_calls=true`（lite 仍强制 `false`）。
- Codex 将协议必填 `include` 合并进客户端列表而非整表替换；DoubaoWork 省略时不再发明 `parallel_tool_calls=true`。
- CodeArts 无工具时省略 `tool_stream`，空锚点不发明 `prompt_cache_key`/`chat_id`；QwenWork 省略时不再发明 `is_reasoning:false` / `is_vl:true`（仅显式客户端意图与已知目录 Images）。
- FreeMilk 与结构化 OpenAI translate 路径在客户端省略时不再发明 `stream_options.include_usage`（原始 OpenAI rewrite 仍保留客户端自带对象）。
- Meta 未知模型 caps 与已知 Muse 一致（`CanDisableThinking`），省略时不再发明目录 `high`；Zhipu 在 OpenAI chat 线上剥离 JSON null 与网关专用字段（`is_reasoning` / `max_input_tokens` 等）。
- OpenCode 在客户端省略 `tool_choice` 时不再发明 Anthropic `tool_choice: {type:"auto", disable_parallel_tool_use:true}`（仅在已有 choice 时附加 parallel=false）；Kiro 省略/未知时不再发明 tool_choice `"auto"`。
- OpenAI-compat 原生准备路径省略 JSON null 采样字段与网关专用键；custom Responses 丢弃系统提示时省略 `instructions` 而不发明 `""`；Command 不再发明 tool-result 的 `toolName:"unknown"`。
- Executor/gateway 在上游省略时不再发明 OpenAI `finish_reason:"stop"`、usage `source:"estimate"`，以及空的 Anthropic text 块 / `end_turn`（仍可从已有 tool payload 推导 tool_calls）。
- Custom OpenAI SSE 聚合 / JSON→SSE 改写在上游省略时不再发明 `finish_reason:"stop"`（仍可从已有 tool payload 推导 tool_calls）。
- Translate 与 MiniMax 的 Anthropic 路径在客户端省略 `tool_choice` 时不再发明 `{type:"auto", disable_parallel_tool_use:true}`（仅在已有 choice 时附加 parallel=false）；CodeArts 有工具但省略 choice 时不再发明 `tool_choice:"auto"`。
- DoubaoWork 区分省略与显式 `tool_choice=auto`（省略时不发明 payload/prompt 子句）；Codex 对 JSON null `instructions` 改为删除而非发明 `""`；Qoder 基础体省略 `is_vl`，空 model→`auto` 打 invent 点。
- WorkBuddy 前置 system 占位与 Codex 强制 `store:false` 以 `protocol_required` 打 invent 点；CodeArts 有工具时的 `tool_stream=true` 在重建体上静默协议填充（无每请求 invent）。
- Codex chat/native 构建路径省略空 `instructions`；非 ChatGPT 仍以 LogInvent（`protocol_required`）发明 `""`；Meta DropSystem 与 custom 一样省略 `instructions`。
- Command 空 `system:""` 以 `protocol_required` 打 invent 点；Kimi 强制 `stream` / `stream_options.include_usage` 省略时静默填充（显式非 true 的 `include_usage` 打 `protocol_override`）。
- 强制 `stream=true` 在客户端省略时不再 LogInvent（经共享 `policy.ForceStreamTrue` / `ForceStreamTrueRaw` 静默协议填充）；仅显式 `stream:false`→true 打 `protocol_override`（WorkBuddy/Trae/Meta/custom/Codex）。ChatRequest 重建路径保持静默。CodeArts `tool_stream`、Command 信封脚手架与 Trae `function` scene 避免每请求 invent 刷屏。
- WorkBuddy/Trae 对无函数名的强制 tool_choice 不再发明 `"auto"`（改为省略字段）；Meta 对 null/空串/`name:""` 省略 tool_choice，并将 `{"type":"auto"}` 映射为字符串形式，不再发明 JSON null。
- Translate / OpenCode / MiniMax 对无名 tool_calls / tool_use 改为丢弃，不再发明 `"tool"`；QwenWork 在客户端省略、`tools:[]` 或 `tool_choice:none` 时省略空 tools 字段。
- Translate / OpenCode / MiniMax 对无 id 的 tool_result / function_call_output 改为丢弃，不再发明 id `"tool"`；DevEco 对无函数名或未知强制 tool_choice 省略字段，不再发明 `"auto"`（tools 保持未收窄）。
- CodeArts / Qoder（adapter + direct）/ QwenWork 在上游省略时不再发明 `finish_reason:"stop"` 或 usage `source:"estimate"`/`"upstream"`（仍可从已有 tool payload 推导 tool_calls）。
- CodeArts 对畸形的已出现 `tool_choice`（未知字符串/对象、无名强制函数）改为省略字段，不再发明 `"auto"`；显式 `"auto"` / `{"type":"auto"}` 仍透传。
- OpenCode / MiniMax 在上游省略时不再发明 `finish_reason:"stop"`（仍可从已有 tool payload 推导 tool_calls）。
- Zhipu SSE 聚合与 Command finish 归一化在上游省略时不再发明 `finish_reason:"stop"`（仍可从已有 tool payload 推导 tool_calls）。
- Kimi SSE 聚合在上游省略时不再发明 `finish_reason:"stop"`（仍可从已有 tool payload 推导 tool_calls）。
- DoubaoWork 在豆包流省略时不再发明 `finish_reason:"stop"` 或估算 usage（仍可从已有 tool payload 推导 tool_calls）。
- Qoder / QwenWork 截断流挽救在上游未给出 finish 时不再发明 `finish_reason:"stop"`（仍可从已有 tool payload 推导 tool_calls）。
- Kiro 在本地补齐 token 计数时不再发明 usage `source:"estimate"`（上游明示计数且带 credits 时仍报告 `source:"provider"`）。
- WorkBuddy Aggregate 在上游省略时不再发明 `id` / `created`；仅当上游实际带了 usage 对象时才设置 usage `source:"upstream"`。
- Trae / Command / Codex / Meta 在上游省略 usage 时不再发明 `source:"upstream"`（与 WorkBuddy/Kiro 一致）。
- OpenCode / MiniMax / custom 在上游省略 usage 时不再发明 `source:"upstream"`（与 Trae/WorkBuddy 一致）。
- Devin 在 Connect 省略 usage 帧时不再发明 `source:"upstream"`（与 Trae/WorkBuddy/Command 一致）。
- Codex `store:false` / lite `parallel_tool_calls:false`：省略打 `protocol_required`；显式冲突值打 `protocol_override`；已是 `false` 保持静默。
- MiniMax / OpenCode / translate 对非法 `max_tokens`（≤0 / 坏 JSON）改为 `protocol_override`（省略仍为 `protocol_required`）。
- Command 丢弃无 id 的 tool_result；Kiro 对无名强制 `tool_choice` 省略；MiniMax 流丢弃无名 tool_use。`response.incomplete`→Chat `finish_reason:"length"` 保持为有意的 Responses↔Chat 语义映射（已注释说明）。
- 可靠性调度拆成 Retry / Cool / 账号与模型作用域：同路由 peer 跳转按失败类型计预算，软熔断可按策略开启，默认限流冷却仍只落在模型级。
- 系统设置保留全局账号路由策略（含最少忙碌）。调度组新增策略覆盖开关：关闭时所有聚合模型跟随全局策略；开启后仅聚合模型使用各自保存的策略。
- 聚合策略选项与全局调度对齐并保留优先级顺序；选路与 seat 排序必须严格按生效策略执行。
- 系统设置现可调节 **soft-open 熔断**、**换号预算**与**墙钟故障转移上限**，持久化为 `reliability_settings`，启动与 PATCH 时生效。
- 路由页展示实时 **自适应 EMA 样本**与 soft-open 计数（`routing_health`），便于观察自适应打分在学哪些座位。
- 新增**自适应**账号调度（`adaptive`）：按近期错误、首字节延迟与进行中负载打分，再加权随机选号，并保留少量探索流量以便恢复中的账号继续被探测。可作为全局策略，也可在开启策略覆盖时用于单个聚合模型。
- 账号调度硬切为四种全局策略：均衡（`weighted-round-robin`）、最少忙碌、主号优先（`fill-first`）、FEFO。调度组在开启策略覆盖时可另选有序（`priority`）。
- 删除 `least-quota-first` / `most-quota-first`。启动时全局与聚合存量值迁到 FEFO；`round-robin` 迁到均衡。PATCH 拒绝旧名。
- 控制台文案区分账号**权重**与成员**顺序**，避免把主号优先/均衡误说成「优先级」。
- 自适应健康样本改为按账号**与**模型分别统计，某一模型抖动不再拖累同账号其他模型；账号级鉴权/额度失败仍会压低该账号全部模型。
- 故障转移增加整次请求的墙钟预算（约 3 倍流式首字节上限，下限 2 分钟、上限 5 分钟），并收紧超时（4 次）与不可用（8 次）的按类型跳转次数，避免多个慢座位把客户端拖到数分钟。
- 线上进程启动时安装个人池 soft-open 熔断（第二次 429 / 短暂 5xx 才冷却；鉴权与额度仍首次即冷却）。同类型重复失败的升级冷却加入 ±12.5% 抖动，避免共享故障同时醒来。
- 用 staticcheck 2026.2.2 全量扫描并清零：删除两处死赋值（OpenAI 兼容流翻译器中未使用的 `toolBlocks` map 取值、Qoder 签到重试后被无条件覆盖的活动列表结果），请求上下文取消检查改用真实 context 而非 `nil`，把在一个布尔表达式里重复调用有状态 `Acquire`/`Consume` 的测试断言拆成独立语句，并完成风格修正（无条件 `TrimSuffix`/`TrimPrefix`、错误串小写、HTTP 状态码常量、结构体类型转换）。
- 对剩余 SA1019 弃用告警注明为协议必需：CodeArts DPoP JWK 的原始 EC 坐标，以及 Qoder/QwenWork 鉴权载荷的 RSA PKCS#1 v1.5 加密，均为上游端点要求的兼容算法。
- 执行 `go mod tidy`，将 `gopkg.in/yaml.v3` 正确记录为直接依赖；`go mod tidy -diff` 已干净。
- 启动 v2 Spec+Hooks 内核：全部适配器的 Provider Spec YAML、统一 conformance C1–C8（fixture）、引擎开关（`CLI2API_ENGINE` / 按供应商 / PCT），以及 Custom `provider-spec-v1` 双读与保存时轻量校验。
- Zhipu Spec+Hooks `PrepareBody` 不再是 identity：强制 SSE、清洗网关 `tool_result_*`、`developer`→`system`，并与 legacy/shadow/v2 引擎对齐。
- Kimi / FreeMilk / OpenCode / OpenAI-compat Spec+Hooks `PrepareBody` 同样离开 identity：强制 SSE（Kimi 另强制 `stream_options.include_usage`）、清洗出线字段，并在需要时 `developer`→`system`。

## 0.8.18 - 2026-12-16

### English

- Split the model catalog into an upstream list and a gateway-allowed list (`catalog=upstream|allowed`); account model views and provider pickers use upstream, while `/v1/models` and other console lists stay gateway-allowed.
- Replace Accounts “Refresh credits” with “Update account status”, which refreshes quota and upstream catalogs then rebuilds the shared display catalog.
- Tag account cooldowns as upstream or gateway and show both clocks on the account card.

### 中文

- 模型目录拆成上游可用与网关允许（`catalog=upstream|allowed`）；账号模型与供应商勾选用上游，`/v1/models` 与其它控制台列表用网关允许。
- 账号页「刷新积分」改为「更新账号状态」：刷新积分与上游目录后重建展示目录。
- 账号冷却区分上游 / 网关，并在账号卡分别展示。

## 0.8.17 - 2026-12-16

### English

- On the account card, clicking the "Partial model cooldown" chip now expands the "Models in cooldown" panel directly (click again to collapse) instead of only showing a hover tooltip. The "More" menu item still works.
- API keys can be copied again from the API keys page after re-entering the current console key. The server keeps an encrypted copy and never includes the secret in list responses.
- Keys created before this change only have a hash, so the copy dialog offers a replacement-key notice instead of a secret.
- Console and gateway model lists now collapse residual duplicate rows that share a provider, region and public model ID (for example a live catalog row next to a proven fallback or alias clone), while preserving merged regions, pricing and declared capabilities. Prefixed proven/alias IDs such as `workbuddy/deepseek-...` now match the bare catalog ID instead of producing a second row.
- A successful check-in — including bulk "check in all", scheduled runs and same-day replays — refreshes that account's model catalog, so the console "catalog stale" state clears from the check-in itself without a separate manual account refresh. Failed catalog fetches still leave the previous timestamp and stale warning in place.
- Added a reusable client-version feed with semantic-version checks, background refresh, environment overrides, and automatic fallback for catalog requests.
- Kimi, WorkBuddy, and OpenCode model catalogs now follow their published npm CLI versions for catalog-only identity headers. Chat and signed requests keep the tested constants, so a newer catalog identity cannot change the chat protocol.
- A failed feed read now retries after one minute instead of waiting the full six-hour TTL, and a burst of concurrent catalog requests starts a single feed read.
- A prerelease `latest` tag is ignored instead of being promoted as a stable release, and an explicit `CLI2API_*_VERSION` pin is sent verbatim (including prerelease or build suffixes).
- WorkBuddy compares a discovered catalog against the tested CLI identity once and falls back when the new identity loses a meaningful share of models, because a mixed desktop/CLI identity can answer 200 with fewer models rather than an error.
- Trae catalog requests move `User-Agent` together with `X-Ide-Version`, so upstream never sees a mixed client identity.
- `CMD_CLI_VERSION` still overrides the Command Code chat version header. The anonymous Command model catalog carries no version header, so Command is not part of automatic discovery.
- Trae catalog headers support `CLI2API_TRAE_VERSION` and `CLI2API_TRAE_CODE`; QwenWork supports per-region `CLI2API_QWENWORK_CN_VERSION` / `_CODE` and `CLI2API_QWENWORK_GLOBAL_VERSION` / `_CODE`, with UA, signature payload, and version headers using the same override.
- New experimental provider: Huawei DevEco Code (`deveco`, CN only) via Huawei browser OAuth (loopback or a pasted callback URL). Chat forwards to cn.devecostudio.huawei.com with the DevEco header set, the DevEco request-body normalizations, context-overflow rewriting, a per-account concurrency gate, and an exitSessionQueue slot release after each turn. The model catalog comes from /codeGenie/modelConfig.

### 中文

- 账号卡片上的「部分模型冷却」标签现在可以直接点击展开「冷却中的模型」区块（再点一次收起），不再只能靠悬停提示或「更多」菜单查看。
- API 密钥现在可以在「API 密钥」页再次复制：输入当前控制台密钥验证通过后，服务端才会解密并返回明文；列表接口不会返回密钥。
- 本次改动前创建的密钥只保存了哈希，复制弹窗会提示新建一把替换密钥，无法恢复原文。
- 控制台与网关模型列表现在会归并“同供应商 + 同区域 + 同公共模型 ID”的残留重复行（例如实时目录行与 proven 兜底行、别名克隆行并存），并保留合并后的区域、价格与已声明能力；`workbuddy/deepseek-...` 这类带供应商前缀的 proven/别名 ID 也能与裸目录 ID 正确匹配，不再产生第二行。
- 签到成功后（包括一键全部签到、定时签到以及当日重复签到）会同步刷新该账号的模型目录，无需再手动刷新账号即可清除“目录过期”；目录拉取失败时仍保留原时间戳和过期提示。
- 新增通用客户端版本源框架，支持语义化版本比较、后台刷新、环境变量覆盖，以及模型目录失败后的自动回退。
- Kimi、WorkBuddy 和 OpenCode 的模型目录请求头会跟随已发布的 npm CLI 版本；聊天与签名请求仍使用经过验证的固定常量，新目录身份不会改变聊天协议。
- 版本源读取失败后改为 1 分钟重试，不再等满 6 小时 TTL；并发目录请求只会触发一次版本源读取。
- `latest` 指向预发布版本时会被忽略，不再把预发布当成稳定版提升；显式设置的 `CLI2API_*_VERSION` 会原样发送（保留预发布或构建后缀）。
- WorkBuddy 会把新目录与经过验证的 CLI 身份对比一次；混搭桌面/CLI 身份可能返回 200 但模型明显变少，此时自动回退到固定版本。
- Trae 目录请求会同步更新 `User-Agent` 与 `X-Ide-Version`，避免上游看到混合客户端身份。
- `CMD_CLI_VERSION` 仍可覆盖 Command Code 聊天的版本请求头；Command 的匿名模型目录不携带版本头，因此不参与自动版本发现。
- Trae 目录头支持 `CLI2API_TRAE_VERSION` 和 `CLI2API_TRAE_CODE`；QwenWork 支持按区域设置 `CLI2API_QWENWORK_CN_VERSION` / `_CODE`、`CLI2API_QWENWORK_GLOBAL_VERSION` / `_CODE`，并保证 UA、签名载荷和版本请求头使用同一覆盖值。
- 新增实验性提供商：华为 DevEco Code（`deveco`，仅国内），走华为浏览器 OAuth 登录（loopback 或粘贴回调地址）。聊天转发到 cn.devecostudio.huawei.com，带 DevEco 必需 header、请求体改写、上下文溢出改写、每账号并发门，以及每轮结束时的 exitSessionQueue 槽位释放。模型目录来自 /codeGenie/modelConfig。

## 0.8.16 - 2026-12-15

### English

- A configured model alias stays callable after its target is unchecked in the available-model list. A direct request for the unchecked model is still rejected.
- The Providers model list and the per-account models dialog no longer fold aggregation members into a synthetic `aggregation` group; every model stays listed under its own provider and region. Aggregation logical IDs remain available on the gateway `/v1/models` and in the dispatch editor.

### 中文

- 已设置的模型别名，在可用模型里取消勾选它指向的真实模型后仍然可以调用。直接请求被取消勾选的模型仍然会被拒绝。
- 供应商模型列表和账号模型弹窗不再把聚合成员折叠进合成的 `aggregation` 分组，所有模型仍显示在各自的供应商与区域下；聚合逻辑模型仍可通过网关 `/v1/models` 和调度编辑器使用。

## 0.8.15 - 2026-12-14

### English

- The check-in time now lives only in provider settings; Settings → General no longer repeats the same schedule, so there is one place to set it.
- The provider clock is always editable: typing a time switches that provider from auto to manual in one step, and the field sits right under the proxy address instead of at the bottom of the dialog.
- A manual time wins over the automatic window, and saving manual mode without a clock is rejected instead of silently falling back to auto.
- Codex requests present the official stable CLI identity, `codex_cli_rs/0.177.4`.
- Custom API balance follows a CC Switch-style usage query: pick a built-in template or write a request-and-extractor script. A wallet balance is shown as a balance, without a credits unit, percentage, or meter. Nothing is queried until the query is enabled.
- Custom API model ids published as `custom/<model>` now route to that account, including when the cross-provider model pool is off.
- Cooldowns are now account + model scoped for every model-attributable failure, not only rate limits: a 5xx, timeout, or empty stream on one model no longer parks the whole account for the other models it still serves.
- A rate limit on the real `auto` catalog model stays model-scoped instead of collapsing into an account-wide cooldown, and a success on `auto` no longer clears every model's cooldown.
- Auth, quota, and worker-readiness failures remain account-wide. The overview live strip no longer pauses an account slot for a model-only cooldown.
- A successful request on an already-healthy account no longer enqueues a pool-state write, so the hot path stops doing two SQLite writes per success.
- Routing snapshots handed to the executor and console are deep copies, so a cooldown written by a concurrent request cannot race a reader of the previous snapshot.
- The gateway keeps more idle upstream connections, and the lazy catalog-refresh gate is bounded, so repeated requests reuse connections and an invalid model name cannot grow process memory.
- Account cards now show a catalog coverage chip: catalog size, alias targets missing from the account, enabled models the catalog does not report, and unknown/empty/stale catalog states, with a tooltip listing each gap.
- The provider alias editor warns when an alias target is absent from the provider catalog, before the alias silently fails to resolve.
- Failover still tries up to four accounts by default. `QODER_MAX_RETRY_ACCOUNTS=0` means "all candidates", a dial/TLS/reset failure moves to the next account without cooling it, and aggregated pools treat `max_attempts=0` as exhaustive.
- Added optional native chat-completions and Anthropic Messages relays. An adapter whose upstream speaks the same wire keeps the client's original body (unknown members, item order, tool/reasoning fields, cache_control, documents); cross-protocol requests return `ErrUnsupported` and fall back to the translation path. Native non-stream replies keep unknown top-level and nested fields.
- Streaming and buffered attempts share one safety layer: response-head deadline, per-read stream idle timer and a separate non-stream total deadline. A relay error after headers no longer tears down the connection, client cancellation is distinguished from an attempt timeout, and an adapter panic becomes one failover-classified attempt.
- Translation parity: Anthropic document blocks, server-tool blocks, `top_k` and extended thinking survive the chat conversion; tool names are normalized once and restored in replies, including replayed calls without declarations; OpenAI `file` parts, Responses tool images and `content_filter` map to their Anthropic counterparts.
- Catalog routing: lazy one-shot refresh on an explicit model miss, `/api/models/coverage`, proven models kept in `/v1/models`, and dangling aliases fall back to the native model ID instead of becoming an accidental `auto` alias. The literal `auto` model falls back to the account's first concrete catalog model.
- Model pool editors keep a multi-account member as one provider card and label logical models separately from catalog models.
- Custom endpoints gain first-byte (60s), stream-idle (90s) and non-stream total (15m) deadlines.
- Refreshed the in-process provider identities to the current official builds: Qoder CLI `1.1.108`, Trae CN `3.4.28` (catalog code held at `20260811`), CodeArts Agent `26.11.400`, Devin CLI `3000.16.16`, Command Code `1.96.0`, Kimi Code CLI `2.4.0`, and Kiro IDE `1.6.42`. Fingerprint- or signature-pinned providers (WorkBuddy, QwenWork, Meta, MiniMax, FreeMilk) keep their validated values.
- The request log detail draws each failover attempt on a shared timeline, so a slow or failed account reads as a bar instead of a row of numbers.
- Usage: credit expiry now shows the provider (and falls back to a short account id when the imported name is only “Account”), so the panel no longer lists ten identical labels.
- Usage: when more than six accounts still hold credits, the expiry legend stays in a bounded vertical scroll box instead of stretching the panel.
- Usage: credits are provider-scoped. A model served by more than one provider hides its aggregate credit total and opens a per-provider split instead; the quota chart stacks by provider.
- WorkBuddy now folds the OpenAI `developer` role into `system` before dispatch. The upstream whitelist rejects `developer` with `400 / 11128`, which is why DSH create mode (plugin instructions sent as `developer`) failed while PTC mode worked.

### 中文

- 签到时间只在供应商设置里维护，「设置 → 通用」不再重复同一份排期，避免两处各设一套。
- 供应商的时间框始终可编辑：改动即从自动切换为手动；字段上移到代理地址下方，不用滚到弹窗底部。
- 手动时间优先于自动窗口；手动模式却没填时间会被拒绝保存，不会悄悄退回自动。
- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.177.4`。
- 自定义 API 的余额按 CC Switch 的用量查询来取：可选内置模板，也可以自己写请求和提取脚本。钱包余额只显示余额，不用积分单位，也不显示百分比和进度条。未启用查询时不会请求上游。
- 模型列表给出的 `custom/<model>` 会路由到对应的自定义 API 账号，跨供应商模型池关闭时也一样。
- 冷却现在按「账号 + 模型」隔离到所有能归属到具体模型的失败，不再只限限流：某个模型的 5xx、超时或空流不会再让同账号的其他模型一起停摆。
- catalog 里真实存在的 `auto` 模型限流也按模型冷却，不再退化成整号冷却；`auto` 成功一次也不会再清掉所有模型的冷却。
- 认证、额度、worker 就绪类失败仍然整号冷却。概览实时队列不再因为单个模型冷却而暂停整个账号槽。
- 已经健康的账号成功一次后不再排队写一次池状态，成功热路径不再每个请求产生两次 SQLite 写入。
- 交给执行器和控制台的池快照改为深拷贝，并发请求写入的冷却状态不会和上一份快照的读取发生数据竞争。
- 网关会保留更多上游空闲连接，懒刷新 catalog 的节流表也加了上限，连续请求可以复用连接，错误模型名也不会让进程内存持续增长。
- 账号卡片新增目录覆盖状态：目录模型数、账号缺失的别名目标、目录未上报的 enabled 模型，以及未知/空/过期目录；tooltip 会逐条列出缺口。
- 供应商别名编辑器在别名目标不在目录时直接给出警告，不再等到别名静默失效才发现。
- 故障转移默认仍最多尝试 4 个账号。`QODER_MAX_RETRY_ACCOUNTS=0` 表示全部候选；dial/TLS/连接重置会换下一个账号且不冷却；聚合调度组的 `max_attempts=0` 同样表示穷尽。
- 新增可选的 chat-completions 与 Anthropic Messages 原生直通：上游同协议时保留客户端原始 body（未知字段、消息顺序、工具/推理字段、cache_control、document）；跨协议请求返回 `ErrUnsupported` 并回退翻译路径。原生非流式回写保留未知的顶层与嵌套字段。
- 流式与缓冲尝试共用一套安全层：响应头截止时间、按读取重置的流空闲计时器和独立的非流式总时限；已发出响应头后的转发错误不再中断连接，客户端取消与单次尝试超时分开判断，adapter panic 收敛为一次可故障转移的失败。
- 翻译对齐：Anthropic document 块、服务端工具块、`top_k` 与扩展 thinking 可穿过 chat 转换；工具名统一清洗并在响应中还原，包含没有声明的重放调用；OpenAI `file`、Responses 工具图片和 `content_filter` 映射到对应的 Anthropic 结构。
- 目录路由：显式模型未命中时做一次性懒刷新，新增 `/api/models/coverage`，`/v1/models` 保留账号实际服务过的模型，悬空别名回退原生 ID 而不再变成指向 `auto` 的幽灵别名；字面 `auto` 在账号未声明时回退到目录首个具体模型。
- 模型池编辑器把一个多账号成员保持为一张供应商卡片，并把逻辑模型与目录模型分开标注。
- 自定义端点增加首字节 60s、流空闲 90s、非流式整体 15m 三层超时。
- 将进程内供应商客户端身份更新到当前官方版本：Qoder CLI `1.1.108`、Trae 国内版 `3.4.28`（模型目录代码仍保留 `20260811`）、CodeArts Agent `26.11.400`、Devin CLI `3000.16.16`、Command Code `1.96.0`、Kimi Code CLI `2.4.0`、Kiro IDE `1.6.42`。WorkBuddy、千问办公、Meta、MiniMax、FreeMilk 等依赖指纹或签名校验的供应商保留已验证的值。
- 请求日志详情把每一次故障转移画在同一条时间轴上，慢账号和失败账号一眼就能看出来，不再只是一行数字。
- 用量：积分到期分布补上供应商标记；导入名为「账号」的账号改用短 ID 兜底，不再出现一列同名「账号」。
- 用量：积分未用完的账号超过 6 个时，到期图例收进固定高度的纵向滚动框，不再把面板撑高。
- 用量：积分按供应商统计。同一模型由多个供应商提供时，不再显示跨供应商合计，点开可查看各供应商各自的消耗；额度图表也改为按供应商堆叠。
- WorkBuddy 出站前把 OpenAI 的 `developer` 角色归一为 `system`。上游白名单不接受 `developer`，会直接返回 `400 / 11128`；DSH 创造模式用 `developer` 下发插件指令，因此创造模式失败、PTC 模式正常的问题由此修复。

## 0.8.14 - 2026-12-09

### English

- Add a per-account "Pool mode (no cooldown)" switch in the account settings. When on, rate-limit, temporary-unavailable, not-ready and quota errors no longer take the account out of rotation; the request still fails over to another account. Auth failures still cool down, and credit/percent floors still apply. Turning it on clears any cooldown the account already has.
- Route zero-price OpenCode models on accounts whose paid quota is exhausted: the catalog now parses `cost.text.input/output.price` and marks a model free only when both are explicitly `0`, and every provider's free models are carried into the routing pool.

### 中文

- 账号设置新增“池模式（不进入冷却）”开关。开启后，限流、临时不可用、未就绪和配额类错误不再把该账号摘出轮询，请求仍会转到其他账号重试；鉴权失败仍会冷却，积分和百分比保底阈值仍然生效。开启时会同时清掉该账号已有的冷却。
- 付费额度耗尽的 OpenCode 账号现在仍可路由零价模型：目录会解析 `cost.text.input/output.price`，仅在输入、输出价格都明确为 `0` 时才标记为免费，并且所有厂商的免费模型都会被写入路由池。

## 0.8.13 - 2026-12-07

### English

- Account cards can now clear a cooldown by hand. The "More" menu has a "Clear cooldown" item that resets the account-wide cooldown and every model cooldown, and the model cooldown panel can clear a single model.
- QwenWork account cards show the spendable balance and each wallet's expiry instead of the subscription remaining figure. A missing used or total amount is no longer filled in as zero usage.
- A missing QwenWork check-in route no longer reports whether today's free credits arrived.
- WorkBuddy no longer rejects Codex requests that keep the caller system prompt. The Codex CLI identity sentence is rewritten before it is sent; the rest of the prompt stays.

### 中文

- 账号卡片支持手动清除冷却。"更多"菜单新增"清除冷却",一键清除账号级冷却和所有模型冷却;模型冷却面板也可以单独清除某个模型。
- QwenWork 账号卡片改为显示可消费余额和各钱包到期时间，不再用订阅剩余额度代替。缺少已用或总额时，不再补成已用 0。
- QwenWork 签到接口不存在时，不再判断今日免费积分是否到账。
- WorkBuddy 不再拒绝保留调用方系统提示词的 Codex 请求。发送前会改写 Codex CLI 的身份句，其余提示词保持不变。

## 0.8.12 - 2026-12-06

### English

- FreeMilk login now opens Google directly and finishes when you paste the `com.googleusercontent.apps…:/oauth2callback?code=…` redirect URL into the wizard. The old 127.0.0.1 forwarder never received the app-scheme redirect and could not be reached from a remote console.

### 中文

- FreeMilk 登录现在直接打开 Google，把 `com.googleusercontent.apps…:/oauth2callback?code=…` 回调地址粘贴进向导即可完成。原来的 127.0.0.1 转发收不到 App scheme 回调，部署在服务器上时浏览器也访问不到。

## 0.8.11 - 2026-12-06

### English

- Add a Custom API provider: one account is one endpoint (base URL + key), with OpenAI Chat Completions, Anthropic Messages, or Responses as the upstream wire and no reverse proxy.
- Custom endpoints get their catalog from `/models` or a manual model list, and their models are routed as `custom/<model>`.
- Console: "Add account" offers a Custom API form — base URL, key, the upstream protocol (OpenAI, Anthropic, or Responses), and an optional model list.
- FreeMilk sign-in follows the app: Google returns an authorization code to the registered redirect, and that code is exchanged before the account login.
- Add an experimental FreeMilk provider. Sign in with Google; the model list comes from the account, and chat uses the hosted free models.
- Kiro overage pull now writes a redacted `[kiro-overage]` log line listing the response keys and overage figures, to diagnose a billed amount that stays at $0.

### 中文

- 新增「自定义 API」供应商：一个账号就是一个端点（Base URL + 密钥），上游协议可选 OpenAI Chat Completions、Anthropic Messages 或 Responses，直连不走反代。
- 自定义端点按 `/models` 或手填列表生成 catalog，模型按 `custom/<model>` 路由。
- 控制台：「添加账号」新增「自定义 API」表单 —— Base URL、密钥、上游协议（OpenAI、Anthropic、Responses）以及可选的模型列表。
- FreeMilk 登录与应用一致：Google 把授权码回到已登记的回调地址，再用这个授权码完成账号登录。
- 新增实验性 FreeMilk 供应商。使用 Google 登录，模型列表从账号获取，聊天走托管的免费模型。
- Kiro 超额"拉取"现在会输出一行脱敏的 `[kiro-overage]` 日志，列出响应字段和超额数值，用于排查已用金额一直为 $0 的问题。

## 0.8.9 - 2026-12-05

### English

- Codex requests present the official stable CLI identity, `codex_cli_rs/0.174.0`.
- A Command Code stream that the upstream ends without a terminal event (`finish-step` / `finish` / `error`) — whether content was already delivered or not — no longer cools the account down. The cut is reported as `upstream_stream_truncated` and the account stays routable, so one truncated answer no longer turns into a burst of `all accounts are cooling down` failures on a single-account route.
- The Command Code truncation error now reports the shape of the stream it saw (event count, bytes, last event type, whether real content arrived) instead of a constant string, so a cut answer can be told apart from an upstream that aborted before producing anything. Prompt and completion text are never included.
- Kiro overage: read the billed amount and cap from `currentOveragesWithPrecision` / `overageCapWithPrecision` when Kiro sends only those keys, so the account card no longer shows $0 used.

### 中文

- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.174.0`。
- 上游未见终态事件（`finish-step` / `finish` / `error`）就结束的 Command Code 流——无论是否已下发内容——不再冷却账号。该类中断以 `upstream_stream_truncated` 上报，账号保持可路由，单账号路由上的一次截断不会再演变成一串 `all accounts are cooling down` 失败。
- Command Code 的截断错误现在会带上实际观测到的流形态（事件数、字节数、最后一个事件类型、是否出现过真实内容），而不是固定文案，因此可以把「答到一半被切」和「上游什么都没产出就中断」区分开。提示词与生成内容不会写入该信息。
- Kiro 超额：当 Kiro 只返回 `currentOveragesWithPrecision` / `overageCapWithPrecision` 时也能读到已用金额和上限，账户卡片不再一直显示已用 $0。

## 0.8.8 - 2026-12-05

### English

- A dispatch-group seat lists every model its provider publishes, including a name another group already uses on a different provider.

### 中文

- 调度组座位会列出该供应商公布的全部模型，包括其他调度组已经在别的供应商上用过的同名模型。

## 0.8.7 - 2026-12-05

### English

- Each account can set its own outbound proxy again. Leave it blank to use that provider and region's proxy, then the global proxy. `direct` or `none` bypasses both.
- A proxy saved on an account before provider settings is used again when it differs from the current provider proxy. A saved value that matches the provider proxy is cleared, so later changes to the provider proxy still apply. Accounts added after provider settings, with no proxy of their own, keep inheriting.
- Huawei Cloud CodeArts accounts now enter quota cooldown and fail over when chat returns TM.00001050 (积分已耗尽). That response was previously treated as an invalid request, so the exhausted account stayed in rotation.

### 中文

- 每个账号可以再次单独设置出站代理。留空则使用该供应商和区域的代理，再留空则使用全局代理。填写 `direct` 或 `none` 会同时绕过这两层。
- 供应商策略出现之前写在账号上的代理，如果和当前供应商代理不同，会重新生效。和供应商代理相同的旧值会被清掉，之后修改供应商代理仍然对这个账号生效。供应商策略上线后新增、且自己没有代理的账号，继续继承。
- 华为云码道聊天返回 TM.00001050（积分已耗尽）时，账号会进入额度冷却并切换到其他账号。此前该响会被当成无效请求，耗尽的账号会继续被调度。

## 0.8.6 - 2026-12-04

### English

- Account check-in records and models modals now declare their data-loader effect dependencies explicitly via `useCallback`, eliminating stale-closure risk when the loader later gains inputs. Pagination size stays stable across account switches, with no duplicate refetch on page-size change.
- Kiro usage again reports estimated prompt-cache reads and writes. Kiro still does not send cache figures, so the gateway tracks prompt prefixes per account for five minutes and reports the repeated part as a cache read.
- Move the SQLite `busy_timeout` setting into the connection DSN so it is applied on every connection opened after an idle recycle or connection-level error, instead of only on the first pooled connection. Lock contention now waits up to 5 seconds before returning `SQLITE_BUSY`, matching the existing `foreign_keys` DSN fix.
- Add browser hardening headers to the operator console and its static assets: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, and `Referrer-Policy: no-referrer`. The public OpenAI/Anthropic gateway endpoints keep their protocol-only response surface unchanged.

### 中文

- 打卡记录与账号模型弹窗的数据加载 effect 现在通过 `useCallback` 显式声明依赖，避免加载函数后续新增入参时产生陈旧闭包；切换账号时分页尺寸保持稳定，调整分页尺寸时不会重复拉取。
- Kiro 用量再次附带估算的提示缓存读写。Kiro 本身仍不返回缓存数字，网关按账号把 prompt 前缀记五分钟，把重复部分报成缓存读取。
- 将 SQLite `busy_timeout` 设置下沉到连接 DSN，使其在空闲连接回收或连接级错误后新开的每一条连接上都生效，而不再只作用于首个池内连接。锁竞争时会先等待最多 5 秒再返回 `SQLITE_BUSY`，与既有的 `foreign_keys` DSN 修复保持一致。
- 为运维控制台及其静态资源增加浏览器加固响应头：`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`。对外的 OpenAI / Anthropic 网关端点保持原有协议响应面不变。

## 0.8.5 - 2026-12-04

### English

- CodeArts account cards show the plan period end date once and the amount of credit that expires within seven days. Individual quota windows no longer show a countdown based on the plan date.
- Doubao Work now uses the account credit balance for availability. An exhausted gift allowance no longer prevents requests while subscription credits remain.
- Kiro no longer garbles the end of a very long tool description or name that contains Chinese or other multi-byte text when it has to be shortened.
- Kiro no longer garbles a long duplicate tool name that contains Chinese or other multi-byte text when it adds a number to keep the name unique.

### 中文

- 码道账号卡片分别显示套餐周期截止日和华为云报告的 7 天内到期积分。各额度窗口不再使用套餐日期显示重置倒计时。
- 豆包工作按账户积分余额判断额度是否耗尽。活动赠送额度用完后，只要订阅仍有余额，账号就可以继续接收请求。
- Kiro 在截短过长的工具描述或工具名时，不再把含中文等多字节字符的结尾截成乱码。
- Kiro 在给重名的长工具名追加数字后缀时，不再把含中文等多字节字符的名字截成乱码。

## 0.8.4 - 2026-12-03

### English

- Kiro drops Anthropic server web search (`web_search_20250305`) and continues the request, so a Claude Code session no longer takes the Kiro pool offline.
- Any other unsupported Anthropic server tool is rejected as an invalid request. The account stays routable.
- Kiro account cards can pull the AWS overage switch and turn it on or off. Turning it on lets that account keep serving after its plan credits run out, billed at the upstream overage rate.
- A Kiro API key account can show the overage state, but the switch stays off because that login has no AWS profile to change.

### 中文

- Kiro 会去掉 Anthropic 服务端网页搜索（`web_search_20250305`）并继续处理这次请求，Claude Code 会话不再把 Kiro 账号池打离线。
- 其它不支持的 Anthropic 服务端工具按无效请求拒绝，账号仍可被调度。
- Kiro 账号卡片可以从 AWS 拉取超额调用开关，并打开或关闭它。打开后，该账号在套餐额度用尽后会按上游超额单价继续服务。
- 使用 API Key 的 Kiro 账号可以查看超额状态，但开关保持关闭，因为这种登录没有可改写的 AWS profile。

## 0.8.3 - 2026-12-03

### English

- Account cards show the first four quota rows by default. Expand the list to see the remaining rows, then collapse it again.
- Doubao Work account cards read the daily task from the desktop campaign to show today's check-in status and streak even when the launch response omits the campaign group.
- Kiro account cards show remaining and used credits under each quota bar, next to the used percentage.
- The overview live panel no longer rebuilds its queue on a timer, so the console stays responsive while many requests are in flight.
- A live poll that does not move a request updates the concurrency trace only. Slot flights, the sweep, and the glow stay as they are.

### 中文

- 账号卡片默认展示前四条额度。可以展开其余额度，也可以再次收起。
- 豆包工作账号卡现在从电脑版活动的每日任务读取签到状态和连续天数，启动接口缺少活动编号时也能显示今天是否已签到。
- Kiro 账号卡片在每条额度进度条下方显示剩余积分和已用积分，与已用百分比一起展示。
- 总览实时面板不再按定时器重画队列，请求很多时控制台也不会卡住。
- 一次轮询如果没有请求换槽，只更新并发走势。槽位飞入、扫光和光晕保持原样。

## 0.8.2 - 2026-12-02

### English

- An aggregation member that names several accounts, or a model with a provider prefix, keeps each checked account and the bare model instead of widening the route to the whole provider.
- An API key limited to aggregation models still lists those logical models. A logical model that can fail over across regions advertises only the capabilities every region can meet, and priority fallback still reaches later seats.
- Command system text keeps its block newline when a blank block is present, and WorkBuddy drops expired quota-cache entries.
- CodeArts accounts now have an explicit graduation-cap action for claiming the current year's monthly student benefit; automatic daily check-in remains unchanged and one-time student verification rewards are never claimed by this action.
- The console receives live account, quota, and check-in updates. A read-only check-in status sync updates the card and does not open the check-in result banner.
- Kiro usage on `/v1/messages` reports the input Kiro measured and the output it produced. Estimated prompt-cache reads and writes are no longer included, so a billing client is not charged a cache-write price for a number Kiro did not send.
- MiniMax Code reads the live model catalog, forwards the client's output limit, and keeps images inside tool results. The account card shows its reasoning levels, credits, and credit-package expiry.
- The dispatch group editor selects reasoning levels explicitly. Leaving them empty still advertises only the levels every member shares.
- The dispatch group editor keeps Save on screen. The attempt order follows the draft, including a keyword or fallback path. The preview button is what asks the classifier.
- Added an experimental in-process OpenCode provider. Paste an API key and choose Go or Zen. Requests follow the official model routing for Responses, Anthropic Messages, or Chat Completions. A Go account shows the official 5-hour, weekly, and monthly usage on its card. Zen has no public usage endpoint, so its card says usage is unavailable.

### 中文

- 聚合成员写了多个账号，或模型名带供应商前缀时，会保留每个勾选的账号和去掉前缀的模型，不再把路线放宽到整个供应商。
- 只能调用聚合模型的 API 密钥仍然能列出这些逻辑模型。可以跨地区切换的逻辑模型只公布每个地区都能满足的能力，优先级回退也会继续尝试后面的座位。
- Command 的系统文本在出现空白块时仍按块保留换行，WorkBuddy 会丢掉过期的配额缓存。
- 码道账号卡新增博士帽按钮，可手动领取当前年份的每月学生专属福利；每日自动签到保持不变，该按钮不会领取一次性学生认证奖励。
- 控制台会实时收到账号、额度和签到变化。只读的签到状态同步会更新卡片，不会弹出签到结果。
- Kiro 在 `/v1/messages` 上报的用量只包含 Kiro 测到的输入和它产出的输出。不再附带本地估算的提示缓存读写，计费方不会把 Kiro 没返回的缓存写入按写入价计费。
- MiniMax Code 读取实时模型目录，转发客户端给出的输出上限，并保留工具结果里的图片。账号卡会显示思考档位、积分和积分包到期时间。
- 调度组编辑器改为显式勾选思考档位。留空时，对外仍只声明所有成员共有的档位。
- 调度组编辑页的保存按钮保持在屏幕上。尝试顺序跟着草稿变，关键字和兜底路径会先反映出来。只有按下预览按钮才会去问分类模型。
- 新增实验性的进程内 OpenCode 供应商。粘贴 API Key 并选择 Go 或 Zen。请求按官方模型路由走 Responses、Anthropic Messages 或 Chat Completions。Go 账号的卡片显示官方的 5 小时、每周和每月用量。Zen 没有公开用量接口，卡片显示额度不可用。

## 0.8.1 - 2026-11-30

### English

- Switching the stats window on Overview and Usage crossfades the numbers and the traffic chart.
- The usage breakdown shows each model, account, or provider as a share of requests. The bar eases, rows glide into their new rank, and pointing at a slice reads that slice.
- Page headings no longer repeat the name already shown in the top bar.
- A dispatch group list leads with the client model ID. The console name sits under it.
- WorkBuddy refresh now checks the stored token with the billing API. A revoked session shows as needing re-login instead of staying ready while check-in fails.
- A billing outage during that check does not mark the account as logged out.
- A billing check that does not finish leaves the account status unchanged, so a timeout cannot turn a revoked session back into ready.

### 中文

- 总览和用量切换统计窗口时，数字和流量图会交叉淡入。
- 用量拆分会显示每个模型、账号或供应商占请求的比例。比例条会滑开，名次变化时行会滑到新位置，指向某一段可以读这一段的数量。
- 页面里不再重复顶栏已经写过的标题。
- 调度组列表第一眼是客户端模型 ID，控制台名称放在下面。
- WorkBuddy 刷新会用账单接口校验已保存的 token。被吊销的会话会显示为需要重新登录，而不会在签到失败时仍显示就绪。
- 这次校验遇到账单接口故障时，不会把账号标成未登录。
- 账单校验没有完成时，账号状态保持原样，因此超时不会把已吊销的会话改回就绪。

## 0.8.0 - 2026-11-27

### English

- Aggregated models can now pin the context window, max output tokens, reasoning levels, and default reasoning effort in the model pool editor; `/v1/models` advertises exactly those values.
- Aggregations without overrides advertise the conservative intersection of their members (smallest window and output, shared reasoning levels) instead of the first member's values, and members are resolved by provider and region rather than by model name alone.
- Requests that carry no reasoning intent use the aggregation's configured default level, and each member provider still maps or clamps the level to what its own model supports.
- Fix the key editor's cross-provider aggregation switch: while it is on, every provider checkbox under it is disabled and visibly greyed out instead of staying clickable, so a saved grant set cannot drift while the key is in provider-neutral mode.
- Fix an aggregation key returning an empty `/v1/models`: the key now lists the enabled logical models from the model pool plus the account aliases it can reach, still folded into provider-neutral names. The gateway also accepts those logical models on the chat path, not just account aliases, so a client that picks a listed model no longer gets `model_not_aggregated`.
- Codex requests present the official stable CLI identity, `codex_cli_rs/0.172.0`.
- Adding a group shows what the two fields are for. The name is only for the console list. The client model ID is the model field in a request, and it cannot be changed after saving. The list and the editor say when a request enters the group: the model matches that ID with no provider prefix, the group is on, and either the system cross-provider pool or the key's aggregation switch is on.
- The menu item is a dispatch group. A request sits above one strategy, and seats line up left to right beneath it. A seat is one provider and one model. Leave accounts empty to use every connected account of that provider, or check several, in the order checked. Each seat card shows the model, the order, and the account names, with extra names as a count. Drag a seat to reorder it. Pan and zoom stay on the canvas. An intent branch is what splits into paths.
- Checking several accounts saves as every account of that provider, so the group can be saved now. Checking exactly one account still stores that account. The editor canvas uses the full width beside the sidebar.
- A sample message previews the path and the attempt order. A classifier model, when set, is called once for that preview; keyword matches stay local.
- Pools saved before this change open as the same member list. Saving keeps failover, weights, and the capabilities advertised on `/v1/models`.
- The overview live panel and the login showcase now use the queue flow: waiting jobs, worker bars, done and failed counts, and a depth chart.
- QwenWork turns with several tool calls that share one upstream index (seen on Qwen4-Max) now return each call separately with its own arguments, so `/v1/responses` streams finish with `response.completed` instead of an invalid-JSON error.
- Reasoning effort now follows the CC Switch rule end to end: a level the client sends is passed through untouched whenever the model declares it, an undeclared level only degrades to the nearest lower declared level, and it is never promoted to the model default — including the WorkBuddy "none" path that used to fall back to the default tier.
- Reasoning effort now degrades the CC Switch way: a level the model does not declare resolves to the nearest lower level it does declare, and never upgrades.
- A request below the model's floor (for example `reasoning_effort: none` against a model that only offers low/high/max) lands on the cheapest declared level instead of the model default, so "do not think hard" no longer becomes full-strength thinking.
- Declared levels are forwarded untouched, and `max` is never downgraded.
- Release notes on the update page and in the sidebar keep their headings, lists, emphasis, quotes, and fenced code, and each change is shown on its own row.
- Tool calls: stop dropping or failing on argument text that is only formatting-damaged. Trailing commas, bare quotes inside a value, missing closing brackets, and prose appended after the object are now repaired before a call is validated, on `/v1/responses`, `/v1/messages`, and the OpenAI compatibility paths.
- Streaming assembly no longer mangles arguments when an upstream resends the whole argument buffer on each chunk, omits `index`, reports `index` 0 for every call, or sends a JSON object where the schema expects a string. Those cases previously produced `{"a":1}{"a":1}` or silently lost fragments, which clients report as "arguments are invalid JSON".
- Arguments genuinely cut mid-string (output-token limit) are still rejected instead of being padded into a valid-looking command, and the error now says the model hit its token limit.
- Streaming tool calls now deliver arguments as one already-normalized string instead of relaying upstream fragments. `/v1/responses` sends the repaired arguments once in `response.function_call_arguments.delta` and repeats them in `.done`, `/v1/messages` sends them at block close, and `/v1/chat/completions` withholds tool frames until the call is complete. Clients that concatenate deltas and clients that read the done event therefore receive identical, valid JSON.
- Arguments truncated mid-string are no longer padded. The unfinished trailing member is dropped, so the call still parses and the tool or model can recover, instead of the round failing with "arguments are invalid JSON".

### 中文

- 聚合模型可在模型池编辑器中配置上下文窗口、最大输出、思考档位与默认思考强度，`/v1/models` 会按配置值对外声明。
- 未配置时聚合改为声明各成员保守的交集（最小窗口与输出、共有的思考档位），不再沿用第一个成员的数值；成员按供应商与区域精确解析，而不是只按模型名匹配。
- 未携带思考意图的请求会使用聚合配置的默认档位，每个成员的供应商仍按自身模型支持的档位做映射与钳制。
- 修复密钥编辑页的跨供应商聚合开关：开启后下方所有供应商复选框置灰且不可选择，避免密钥处于供应商中立模式时仍能改动已保存的供应商授权。
- 修复聚合密钥的 `/v1/models` 为空：现在会返回模型池里已启用的跨供应商聚合模型，以及这把密钥可访问账号上配置的公共别名，并继续折叠成不显示供应商的名称；网关在对话链路也会接受这些聚合模型（不再只认账号别名），客户端从列表选中模型后不会再收到 `model_not_aggregated`。
- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.172.0`。
- 新增调度组时，两个输入会写明用途。名称只在控制台列表里辨认。客户端模型 ID 是请求里的 model，保存后不能改。列表和编辑页会写明请求何时进入这组：model 等于这个 ID 且不带供应商前缀，本组开着，并且系统跨 Provider 模型池或这把密钥的跨供应商聚合至少开一个。
- 菜单叫调度组。请求在上，下面是一种策略，座位从左到右排开。一个座位是一个供应商、一个模型。不选账号就用这个供应商已接入的全部账号，也可以勾上多个，顺序按勾选先后。座位卡片上能看到模型、账号数量、顺序和账号名字，多出来的用数字收起。座位可以拖动换位。平移和缩放只影响画布。意图分支才会再分成路径。
- 勾了多个账号时，保存按这个供应商的全部账号写入，所以现在可以保存。只勾一个账号时，仍只记那一个。编辑画布会用上侧栏旁边的整行宽度。
- 可以用一条样例消息预览命中的路径和尝试顺序。配置了分类模型时，预览会调用它一次；关键词匹配在本地完成。
- 这次改动之前保存的模型池会按原来的成员列表打开。保存后仍保留故障转移、权重，以及 `/v1/models` 上声明的能力。
- 总览的实时面板和登录页示意改成队列流：等待中的任务、工人进度条、完成与失败计数，以及深度图。
- 千问办公上游在同一轮内用同一个 index 返回多个工具调用（Qwen4-Max 可见）时，现在会拆成各自独立、参数完整的调用，`/v1/responses` 流式请求能正常发出 `response.completed`，不再报参数 JSON 无效。
- 思考强度按 CC Switch 规则处理：客户端传来的档位只要模型声明过就原样透传，未声明时只向下退到最近的已声明档位，绝不再被提升为模型默认档——WorkBuddy 原先回落到默认档的「none」分支也一并修正。
- 思考强度改为按 CC Switch 的方式降级：模型没有声明的档位解析为它声明过的最近更低档，且永不升档。
- 请求低于模型最低档时（例如对只提供 low/high/max 的模型传 `reasoning_effort: none`），落到最低可用档而不是模型默认档，因此「不要高强度思考」不会再变成满档思考。
- 模型声明了的档位原样下发，`max` 永不被降级。
- 更新页和侧栏里的更新说明会保留标题、列表、强调、引用和代码块，每一条改动单独成行。
- 工具调用：参数文本只是格式损坏时不再丢弃或直接报错。结尾多余逗号、值内部裸引号、缺少闭合括号、对象后面跟了一段解释文字，都会先修复再校验，覆盖 `/v1/responses`、`/v1/messages` 和 OpenAI 兼容路径。
- 流式拼接不再被上游的坏习惯整坏：上游每帧重发完整参数缓冲、省略 `index`、所有调用都写 `index:0`、或者该给字符串却给了 JSON 对象，以前会拼出 `{"a":1}{"a":1}` 或静默丢片段，客户端那边就报「arguments are invalid JSON」。
- 真被输出 token 上限截断在字符串中间的参数仍然报错（不会补成看起来合法、实际却不是模型本意的命令），并在错误里说明是触到 token 上限。
- 流式工具调用不再把上游碎片直接转发，而是一次性下发已经归一化好的参数：`/v1/responses` 在 `response.function_call_arguments.delta` 给出修复后的完整参数并在 `.done` 重复一次，`/v1/messages` 在 block 收尾时发，`/v1/chat/completions` 把工具帧拦到调用结束再发。因此「拼接 delta 的客户端」和「读 done 事件的客户端」拿到的是同一份合法 JSON。
- 截断在字符串中间的参数不再补齐：只丢弃尾部未完成的那个成员，调用仍然能解析，交给工具或模型自己纠正，而不是整轮报「arguments are invalid JSON」。

## 0.7.45 - 2026-11-24

### English

- Release the implicit region latch on cross-provider routes so a bare model shared by multiple providers can fail over to another supplier.
- Keep the Qoder global/CN region isolation for provider-scoped routes.
- Preserve the retry budget after the first pick instead of shrinking it to the pinned region's account count.
- Give each priority tier its own retry budget so sibling accounts cannot consume the whole budget before a lower-priority provider is reached.
- Apply account model aliases in the legacy worker request path.
- Add `account_id` to aggregation members so one logical model can target a specific account/deployment instead of fanning out over every account of a provider.
- Persist the field in SQLite and expose it through the console API and model pool editor.
- Keep legacy members without `account_id` on the existing provider/region pool behavior.
- Cross-provider model pool saves now validate every member against the provider policy. A disabled model is rejected instead of being stored as a dead route.
- An aggregated logical model is no longer listed in `/v1/models` when provider policy filters out every one of its members.
- Align reasoning conversion with CC Switch: accept `ultra` as the deepest tier and normalize Anthropic `thinking.budget_tokens` (2048 / 8192 / 16384 / 24576) onto the catalog-driven reasoning ladder.
- Unify provider reasoning intent parsing behind one shared parser while keeping each provider's legacy wire behavior: explicit `thinking:{"type":"disabled"}` stays a separate off switch, and effort strings, effort objects, and enable-thinking flags resolve as before.
- Canonicalize protocol usage across Anthropic, OpenAI chat, and Responses streams: `input_tokens` now excludes cache read/write, cache buckets are always reported, and usage fields from provider aliases (`cache_read_input_tokens`, `cached_tokens`, `cache_creation_input_tokens`) are folded into one shape.
- Keep Trae max mode client-owned: only an explicit `is_max_mode` request is forwarded, never inferred from the catalog or a stored console setting.
- CodeArts requests that the upstream rejects as an unsafe image now fail once with a 400 instead of failing over across every account.
- Codex model catalog adds `gpt-6.2-sol` (GPT-6.2-Sol) and `gpt-6.2-astra` (GPT-6.2-Astra) from the upstream client / CLIProxyAPI list, using the same slim field shape as the 6.1 entries. `gpt-6.2-sol` routes at a 500K context window, `gpt-6.2-astra` at 272K.
- Split console pages into per-route chunks so the first screen loads less JavaScript; rejected chat attachments now use the console toast instead of a browser alert.
- The overview resource panel now follows the backend's 30s sample cadence instead of polling every 5s, account countdowns share one timer, and runtime logs stop polling while the tab is hidden.
- Request statistics now stream the window once instead of running about ten SQL scans; the local 20k-row benchmark drops from ~227 ms to ~57 ms per call.
- The expanded live card now polls at 800ms instead of 400ms, and the inflight depth chart loads only when expanded. The 60s concurrency sparkline stays on Recharts inside that lazy card, so the 316 kB chart bundle remains outside the default console preload.
- The console shell keeps its HeroUI primitives (Drawer, Button, Tooltip, Skeleton) per the design system; the first-screen win comes from route-level lazy pages plus an on-demand update dialog. The entry chunk is 431.4 kB (130.6 kB gzip) with a 348 kB preload group (shim 13 kB, shared HeroUI chunk 94 kB, i18n 148 kB, GSAP 93 kB), down from the previous 461 + 239 + 94 + 13 kB.
- Provider-wide settings now live in a modal on the Models page. Account editing keeps only name, concurrency, and priority; provider policy owns floors, proxy, system-prompt handling, aliases, enabled models, and check-in time. Saving provider settings closes immediately and re-filters the cached catalog in the background instead of waiting for an upstream refresh.
- The Models page groups models into one card per connected provider and region, with a model count in the header. The provider filter lists only connected provider/region pairs, defaults to the first one, and the redundant "Model catalog" intro header is gone. A provider restricted to a selected model list no longer shows `auto`.
- The cross-provider model editor keeps its header and footer visible and scrolls the form body on short screens. Members are configured by provider, region, and model only; the account is chosen automatically from the provider account pool instead of being pinned in the editor. The editor lists only connected provider/region combinations and models enabled by that provider's policy.
- Account cards show the upstream check-in state (`already`, `pending`, `skipped`, or `unknown`) with the last sync time, and scheduled check-in defaults to automatic mode based on the upstream window.
- Added a "Cross-provider model pool" page between Models and Access. It appears only while the existing cross-provider model pool setting is enabled, and toggling that setting updates the navigation immediately.
- You can now define logical models that aggregate multiple real provider models behind one client-facing ID, for both same-named models across providers and differently named models. Each logical model has its own routing strategy (priority order, round robin, fill first, or FEFO), failover settings, and an ordered, weighted member list.
- `/v1/models` now exposes the logical IDs instead of the aggregated per-provider entries; member capabilities are merged conservatively. Logical models are served through the existing route loop and failover/cooldown system, with cooldowns recorded against the real member model. The per-model strategy (priority order by default, round robin, fill first, FEFO) and member weights are honored during routing; priority order keeps using the first healthy member and falls through on failure.
- An account whose first health probe fails no longer stays in `error` until an operator clicks Refresh. The maintenance watchdog now re-runs the full account refresh for a worker that answers `/health` but is still absent from routing, throttled to once every two minutes per account. This covers both the boot-time probe racing a worker that has not bound its port yet and a worker that came back through crash recovery — either case previously left the account, and every model only it could serve, unrouteable.
- A request no enabled account can serve is now answered with `503 no_accounts` instead of the generic `502 upstream_error` the gateway synthesizes for unclassified failures. That 502 read as an origin outage (a proxy in front of the gateway replaced it with its own Bad gateway page) while the real cause was local routing, and a 429 would have made SDKs auto-retry on a fixed schedule a condition only the account watchdog can heal. The `Retry-After` hint matches the watchdog's two-minute per-account re-probe cadence. A key that cannot use the requested provider gets `403 provider_not_allowed`, and an instance with no accounts at all gets `503 no_accounts_configured`.
- API keys can now enable cross-provider model aggregation. An aggregation key's `/v1/models` returns only the public model aliases its granted accounts define, folded into one provider-neutral name per alias; requests still route through the account pool and may only call those names.
- Account model aliases appear in `/v1/models` for ordinary keys too: one public name can route to a different native model per account and provider, while an existing real model id always wins over an alias.
- The key editor now scrolls its provider list so the save/cancel footer stays reachable on shorter screens.
- MiniMax Code accounts now support daily check-in across the console: card status, manual and bulk check-in, check-in history, and scheduled auto check-in.
- Added a one-click model availability check on the Models page. It sends one minimal 1-token, thinking-disabled live request per model per available account, then reports per-account reachability and latency without changing routing cooldowns or the Usage page totals; each probe still consumes one real 1-token upstream request from that account's quota.
- The Models page status column now shows the latest availability result instead of custom/default settings, and the action column is labeled Model details.
- Removed the console reasoning-strength default selector. The Models page now shows the maximum context, the reasoning levels each model actually declares, and image input capability.
- Keep aggregate logical-model sessions bound to a member account instead of resetting to the general pool on every turn.
- Bind a streaming request as soon as the upstream accepts the response headers/first event, not after the body ends; a follow-up turn can then reuse the same account while the first stream is still running.
- Always bind, cool down, and fail over by pool account ID. Worker response labels are never used as routing keys.
- Invalidate a session binding on failover, including sticky escapes.
- Canonicalize provider cache token fields so reported cache usage is stable across provider protocols.
- Aligned the in-process client identities with the current official builds: Qoder CLI `1.1.96` (Bun `1.4.4`, global inference on `api2.qoder.sh`), WorkBuddy desktop `5.11.3` CN / `5.11.4` Global with bundled CLI `2.176.0`, Trae CN `3.4.24` (AI extension `2.3.106768`, version code `20260212`), and QwenWork `2.1.0` build `26111906` with COSY `1.1.71`.
- WorkBuddy chat now sends the desktop `5.11.3`/`5.11.4` UA, `X-Client-*` identity and `X-Agent-Runtime: local-agent`, and drops the obsolete `X-Root-Request-ID`/`X-No-*` placeholders. Billing and check-in use the desktop AuthService shape (`axios/1.16.1`, a fresh `X-Request-ID`).
- WorkBuddy CN now uses the official primary entry `www.workbuddy.cn`; the old `copilot.tencent.com` host still resolves, but the client no longer sends there by default.
- A provider restricted to a selected model list no longer shows `auto`; it stays visible only while that provider keeps the full model catalog.
- Provider-level floors, proxy, system-prompt handling, aliases, enabled models, and check-in time are now stored as one policy per provider/region. The policy is the single source of truth: account reads overlay it at runtime, saving it refreshes the live pool instead of writing the same values back to every account, and new or imported accounts inherit it automatically. Existing provider groups are seeded once at startup from their current account values without rewriting account rows.
- Qoder check-in now counts a reward as already claimed only when the upstream says so. A blocked or closed campaign stays a failure and can be retried later the same day.
- Codex requests present the official stable CLI identity, `codex_cli_rs/0.171.0`.
- Added `least-quota-first` and `most-quota-first` routing strategies for both global account scheduling and aggregation model pools. They rank accounts by remaining quota ratio and place accounts with unknown quota last.
- Fixed model-pool strategy overrides so FEFO candidate counting matches account selection, and normalized stored aggregation strategies so legacy/case-variant values do not silently fall back to round robin.
- Aggregated model-pool failover no longer pins the first member's region or recomputes the plan's attempt budget, so cross-provider members stay reachable and MaxAttempts is honored.
- Check-in status is now read from the provider instead of trusting the last local attempt. The account API returns upstream `already`, `pending`, `skipped`, or `unknown`, with the last sync time.
- One-click check-in now runs up to four accounts in parallel instead of waiting through the scheduled check-in gap, so a full account set no longer stalls for tens of seconds.
- WorkBuddy queries `/v2/billing/meter/checkin-activity-status` before claiming. Inactive campaigns and same-day repeats are reported as `skipped`/`already` without a duplicate claim. The Global edition no longer advertises or attempts daily check-in because the official desktop disables it.
- Scheduled check-in is automatic by default: the upstream daily window start plus one hour (Qoder 10:00 → 11:00, other providers 00:00 → 01:00). Manual provider times still override auto mode.
- Check-in scheduling uses the provider server clock (`Asia/Shanghai`), not the operator PC's local timezone.
- A campaign status that carries no per-day flag (CodeArts) is treated as provisional until 02:00 Asia/Shanghai; an "already claimed" replay during the first two hours of the day is not recorded as today's success, and the scheduler retries at 02:05, 12:05, and 21:00.
- CodeArts reports `already` only for the `USER_LOGIN` daily campaign, not for a used-up new-user or student reward, and posts the IDE's confirmation step when the claim returns a benefit id.
- WorkBuddy now merges adjacent assistant tool-call messages before sending them upstream, so a split Codex replay no longer fails with tool-call sequence error 11148.

### 中文

- 跨供应商裸模型路由不再被第一次选中的 region 隐式锁住，失败后可以切换到其他供应商。
- Qoder 等 provider-scoped 路由继续保持 global/CN 区域隔离。
- 首次选号后保留原重试预算，不再按 pinned region 的账号数量缩小 attempts。
- 每个 priority tier 使用独立重试预算，避免第一供应商的 sibling accounts 耗尽全局预算，导致低优先级供应商完全无法被尝试。
- legacy worker 请求路径也应用账号模型别名。
- 聚合成员新增 `account_id`，让一个逻辑模型可以固定到一个具体账号/deployment，而不是默认在该供应商下扇出到所有账号。
- 该字段持久化到 SQLite，并通过控制台 API 和模型池编辑器暴露。
- 未填写 `account_id` 的旧成员保持原有 provider/region 池行为。
- 保存跨 Provider 模型池时会逐个校验成员是否符合供应商策略。未启用的模型会被拒绝，不会再存成无法路由的死成员。
- 当供应商策略把所有成员都过滤掉时，聚合逻辑模型不再出现在 `/v1/models` 中。
- 推理转换对齐 CC Switch 约定：接受 `ultra` 作为最深档，并把 Anthropic `thinking.budget_tokens`（2048 / 8192 / 16384 / 24576）归一化到由 catalog 驱动的推理档位。
- 用统一的解析器处理各供应商的推理意图，同时保持各自的旧有请求行为：`thinking:{"type":"disabled"}` 仍是独立的关闭开关，effort 字符串、effort 对象和 enable-thinking 开关的解析结果不变。
- 统一 Anthropic、OpenAI chat 和 Responses 流的 usage 口径：`input_tokens` 不再包含缓存读写，缓存字段始终上报，并把供应商别名（`cache_read_input_tokens`、`cached_tokens`、`cache_creation_input_tokens`）折算为同一形状。
- Trae 的 Max 模式保持由客户端决定：只有请求显式带上 `is_max_mode` 才透传，不再从 catalog 或控制台保存的设置推断。
- CodeArts 上游判定图片内容不安全时，请求现在直接以 400 失败一次，不再对所有账号逐个故障转移。
- Codex 模型目录新增上游客户端 / CLIProxyAPI 列表中的 `gpt-6.2-sol`（GPT-6.2-Sol）与 `gpt-6.2-astra`（GPT-6.2-Astra），字段结构与 6.1 条目一致。`gpt-6.2-sol` 按 500K 上下文窗口路由，`gpt-6.2-astra` 为 272K。
- 控制台页面按路由拆包，首屏加载的 JavaScript 更少；聊天不支持的文件改用控制台提示，不再弹浏览器 alert。
- 概览资源面板改为对齐后端 30 秒采样节奏，不再每 5 秒重复请求；账号冷却倒计时共用一个定时器；运行日志在标签页隐藏时停止轮询。
- 请求统计改为单次扫描窗口并在 Go 内聚合，本机 20,000 行基准从约 227 ms/次降到约 57 ms/次。
- 展开态实时卡片轮询从 400ms 放慢到 800ms；inflight 深度图表只在展开时加载。60 秒并发曲线仍使用 Recharts 并位于该懒加载卡片内，316 kB 图表包依旧不进入控制台默认预加载。
- 控制台外壳按设计规范保留 HeroUI 原语（Drawer、Button、Tooltip、Skeleton）；首屏收益来自路由级拆包和按需加载的版本更新弹窗。入口为 431.4 kB（gzip 130.6 kB），预加载组 348 kB（shim 13 kB、HeroUI 共享块 94 kB、i18n 148 kB、GSAP 93 kB），此前为 461 + 239 + 94 + 13 kB。
- 供应商级设置改为模型页上的统一弹窗。账号编辑只保留名称、并发和优先级；积分/百分比保底、代理、系统提示词处理、别名、可用模型和签到时间由供应商策略统一管理。保存供应商设置后弹窗立即关闭，已缓存目录在后台重新过滤，不再等待上游刷新。
- 模型页按已接入的供应商与区域分组，每个供应商一张卡片，标题显示模型数量。供应商筛选只列出有账号接入的供应商/区域并默认选中第一个，顶部冗余的“模型目录”说明栏已移除。限制为勾选模型的供应商不再显示 `auto`。
- 跨 Provider 模型编辑器在矮屏下固定标题和底部操作区、让表单内容独立滚动。成员只按供应商、区域和模型配置，账号由供应商账号池自动选择，不再在编辑器里指定单个账号；编辑器只列出已接入的供应商/区域和该供应商策略启用的模型。
- 账号卡片显示上游签到状态（已签到、未签到、未开放或状态未知）和最近同步时间；自动签到默认按上游窗口自动排期。
- 在“模型”和“接入与调试”之间新增“跨 Provider 模型池”页面；仅当现有的跨 Provider 模型池开关开启时出现，切换开关后导航会立即更新。
- 现在可以定义逻辑模型，把多个真实供应商模型聚合到同一个客户端 ID 下，既支持跨供应商的同名模型，也支持不同名称的模型。每个逻辑模型都可以单独配置路由策略（优先级顺序、轮询、优先填满或 FEFO）、故障转移规则，以及有序带权重的成员列表。
- `/v1/models` 现在返回聚合后的逻辑 ID，而不再展示被聚合的逐供应商条目；成员能力按保守方式合并。逻辑模型复用现有选路与故障转移/冷却体系，冷却记录在真实成员模型上。每个逻辑模型的策略和成员权重现在真正参与选路；优先级顺序会持续使用第一个健康成员并在失败时顺延，未配置时默认按优先级顺序。
- 首次健康探测失败的账号不再卡在 `error` 状态等人工点刷新：维护看门狗现在会对「`/health` 有响应但没进路由」的 worker 重跑一次账号刷新，每个账号两分钟最多一次。既覆盖开机时探测早于 worker 绑定端口的竞态，也覆盖崩溃恢复后重新拉起的 worker——这两种情况以前都会让该账号（以及只有它能提供的模型）一直不可路由。
- 没有任何可用账号的请求现在返回 `503 no_accounts`，不再落到网关对未分类错误兜底的 `502 upstream_error`。那个 502 看起来像源站故障（网关前面的代理还会把它替换成自己的 Bad gateway 页），实际原因是本地路由；而 429 会让 SDK 按固定节奏自动重试一个只有账号看门狗才能恢复的问题。`Retry-After` 与看门狗每账号两分钟的重探节奏一致。密钥无权使用请求的 provider 时返回 `403 provider_not_allowed`，实例里一个账号都没有时返回 `503 no_accounts_configured`。
- API 密钥可以开启「跨供应商模型聚合」。开启后，`/v1/models` 只返回该密钥可访问账号上配置的公共模型别名，并按别名合并成一条、不显示供应商；请求仍按账号池路由，且只能调用这些聚合名称。
- 普通密钥的 `/v1/models` 也会展示账号模型别名：同一个公共模型名可以按账号和 Provider 路由到不同的原生模型；与真实模型同名的别名不会覆盖真实模型。
- 密钥编辑弹窗在屏幕较矮时改为滚动供应商列表，保存与取消按钮始终可见。
- MiniMax Code 账号现已支持每日签到：账号卡片状态、手动/一键签到、签到记录以及定时自动签到均已接入。
- 模型页新增一键可通性检查：对“每个模型 × 每个可用账号”发送一次仅 1 token、关闭思考的真实请求，返回逐账号可通状态与延迟，且不会改变路由冷却状态或用量页统计；每次探测会真实消耗该账号的一次 1 token 上游额度。
- 模型页状态列改为显示最近一次可通性检查结果，不再显示默认/自定义；操作表头改为“模型详情”。
- 移除控制台推理强度默认选择器；模型页改为展示最大上下文、每个模型实际声明的思考档位和图片输入能力。
- 聚合逻辑模型的会话持续绑定到成员账号，不再每轮重置为通用路由池。
- 流式请求在上游接受响应头/首个成功事件时就完成绑定，而不是等整个响应体结束；第一轮流式请求尚未结束时，下一轮也能复用同一账号。
- 绑定、冷却和故障转移全部使用 pool account ID；worker 回写的响应标签不会作为路由键。
- 发生 failover 时失效会话绑定，包括 sticky-escape 场景。
- 统一各 provider 的缓存 token 字段口径，让上报的缓存用量在不同协议下保持稳定。
- 将进程内客户端身份对齐到当前官方客户端：Qoder CLI `1.1.96`（Bun `1.4.4`，国际版推理走 `api2.qoder.sh`）、WorkBuddy 国内桌面端 `5.11.3` / 国际版 `5.11.4`（内置 CLI `2.176.0`）、Trae 国内版 `3.4.24`（AI 扩展 `2.3.106768`，版本码 `20260212`）、千问办公 `2.1.0`（构建 `26111906`，COSY `1.1.71`）。
- WorkBuddy 对话改用桌面端 `5.11.3` / `5.11.4` 的 UA、`X-Client-*` 身份和 `X-Agent-Runtime: local-agent`，去掉过时的 `X-Root-Request-ID` / `X-No-*` 占位头；积分与签到改用桌面 AuthService 的 `axios/1.16.1` 身份和每次新生成的 `X-Request-ID`。
- WorkBuddy 国内版改用官方主入口 `www.workbuddy.cn`；旧的 `copilot.tencent.com` 仍能解析，但客户端默认不再请求。
- 限制为勾选模型的供应商不再显示 `auto`；只有保持完整模型目录的供应商才会保留该目录项。
- 积分/百分比保底、代理、系统提示词处理、别名、可用模型和签到时间改为按供应商/区域保存的统一策略。策略是唯一事实源：账号读取时在运行时叠加，保存策略只刷新池子，不再把同一组值写回每个账号；新建或导入账号会自动继承。已有供应商分组会在启动时用现有账号值一次性生成策略，同样不写账号行。
- Qoder 签到只在上游明确表示已领取时记为已签到。活动被拦截或未开放仍记为失败，当天可以再试。
- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.171.0`。
- 新增 `least-quota-first`（剩余额度最少优先）和 `most-quota-first`（剩余额度最多优先）路由策略，全局账号调度和模型池都可使用；按剩余额度百分比排序，额度未知的账号排在最后。
- 修复模型池策略覆盖时 FEFO 候选计数与实际选号不一致的问题，并在读取存储的模型池策略时做归一化，避免历史大小写或旧值静默退回轮询。
- 聚合模型池的故障转移不再锁定首个成员的 region，也不再重算尝试预算，跨供应商成员仍可被尝试，配置的 MaxAttempts 会被遵守。
- 签到状态改为读取上游真实状态，不再只信任本地上一次执行结果。账号接口返回上游的已签到、未签到、未开放或状态未知，并标注最近同步时间。
- 一键签到改为最多四个账号并行执行，不再逐个等待定时签到间隔，整批账号不会再卡几十秒。
- WorkBuddy 在领取前先查询 `/v2/billing/meter/checkin-activity-status`。活动未开启和今日已签分别返回 `skipped` / `already`，不会重复领取。由于官方国际版桌面端关闭了签到，国际版不再声明或尝试每日签到。
- 自动签到时间默认改为“上游每日窗口开始 + 1 小时”（Qoder 10:00 → 11:00，其他供应商 00:00 → 01:00）。供应商设置切换为手动时仍按手动时间执行。
- 签到排期按供应商服务器时钟（`Asia/Shanghai`）计算，不再跟随电脑本地时区。
- 不带“当天”字段的活动状态（CodeArts）在服务器时间 02:00 前仍视为待确认；前两小时的“已领取”回放不会被记成今天的成功，调度会在 02:05、12:05、21:00 重试。
- CodeArts 只有 `USER_LOGIN` 每日活动才显示“已签到”，不会再把已用完的新用户/学生奖励当成今天已签；领取返回 benefit id 时补发 IDE 的确认请求。
- WorkBuddy 会先把相邻的助手工具调用合并再发给上游，拆开的 Codex 回放不再因工具调用顺序错误 11148 失败。

## 0.7.44 - 2026-11-20

### English

- Anthropic Messages streams now report `input_tokens` in the final `message_delta`; it was missing before, so clients saw 0 input. Across all providers, Anthropic `input_tokens` now counts only the uncached part of the prompt, with `cache_read_input_tokens` and `cache_creation_input_tokens` carrying the rest, matching Anthropic's own usage format.
- Kiro requests now report estimated prompt-cache reads and writes. Kiro does not return cache figures, so the gateway tracks prompt prefixes per account for five minutes, the way Kiro-Go does, and reports the repeated part as a cache read. The figures are estimates.
- Kiro output tokens are estimated more closely (separate weights for letters, digits, punctuation and CJK text), and token counts are now read from more upstream usage shapes when Kiro does send them.

### 中文

- Anthropic Messages 流式响应现在会在最后的 `message_delta` 中返回 `input_tokens`，之前缺失导致客户端看到的输入为 0。所有渠道的 Anthropic `input_tokens` 现在只计未命中缓存的部分，其余由 `cache_read_input_tokens` 和 `cache_creation_input_tokens` 表示，与 Anthropic 官方用量格式一致。
- Kiro 请求现在会返回估算的缓存读取和缓存写入。Kiro 本身不返回缓存数据，网关参照 Kiro-Go 按账号记录 5 分钟内的提示前缀，重复部分计为缓存读取。该数值为估算值。
- Kiro 输出 Tokens 的估算更准确（字母、数字、标点和中日韩文字分别计权），Kiro 返回 Token 数时也能识别更多上游用量格式。

## 0.7.43 - 2026-11-20

### English

- The request detail dialog in Logs is regrouped: errors show first as an alert, followed by a summary of status, model, tokens, credits and latency, then call info, attempts and diagnostics. Attempts now show account names and per-attempt latency, and bytes read are formatted.

### 中文

- 日志页的请求详情弹窗重新排版：错误以提示框置顶，接着是状态、模型、Tokens、消耗和延迟的摘要，再分组展示调用信息、尝试记录和诊断。尝试记录改为显示账号名称和每次尝试的耗时，读取字节数也做了格式化。

## 0.7.42 - 2026-11-20

### English

- Kiro account cards now show the subscription tier (Free / Pro / Pro+ / Power) and label the credit meter as credits instead of `INVOCATIONS`.

### 中文

- Kiro 账号卡片现在会显示会员类型（Free / Pro / Pro+ / Power），积分额度的单位也从 `INVOCATIONS` 改为显示为积分。

## 0.7.41 - 2026-11-20

### English

- Tidy the account card: the state shows once in the header chip, the runtime strip dims while the account is healthy, quota reads as remaining with used / total and percent, check-in fits on one line, and the action bar stays on one row with models, cooldowns, check-in, records, export, and delete under More.

### 中文

- 整理账号卡片：状态只在头部 Chip 显示一次，账号正常时运行状态条降低对比度，额度改为显示剩余量并附已用 / 总量和百分比，签到合并为一行，操作栏固定一行，模型、冷却、立即签到、签到记录、导出、删除收进「更多」。

## 0.7.40 - 2026-11-20

### English

- Added full account export/import on the Accounts page. Export all providers' accounts and their settings to one JSON file, copy it to another computer, and import it there to restore them.
- The export file includes stored sign-in credentials; keep it private.
- One-click check-in now runs on the server across every eligible account, regardless of the current browser filter/page or per-account timezone parsing. It honors the system setting for disabled accounts, reports `success`, `already`, `skipped`, and `error` separately, and no longer treats upstream `skipped` as a failure.
- Scheduled check-in now retries `skipped` attempts in the existing 21:00 retry window instead of treating them as completed for the whole day.
- Huawei Cloud CodeArts (码道) now uses the credit-only model catalog: the retired free-benefit gateway is no longer queried and `maas_type: benefit` is never sent. Unknown model ids are rejected locally before a billable chat request, and daily check-in claims only campaigns the server marks eligible. The remote-image inlining behaviour is preserved.
- Add a Doubao Work (豆包工作) provider (`doubaowork`) that turns a Doubao Work subscription into OpenAI-compatible models on the gateway, with per-account model catalogs, quota, and read-only check-in status.
- Add accounts by pasting a web-session Cookie from a logged-in doubao.com session; the server validates it on import. The gateway runs headless, so there is no browser or desktop-client auto-login.
- Chat encodes full history, tool definitions, and structured-output requirements into a single upstream request and streams the reply back as OpenAI deltas; tool-call replies tolerate fenced, extended, and truncated JSON.
- Doubao Work images are not supported on this route (the upload endpoint needs a client-side signature), so image parts are rejected with a clear message rather than silently dropped.
- Check-in status is read-only: it shows whether you checked in today and the streak, but never issues a claim request, because a failed claim consumes that day's reward with no way to recover.
- Risk-control/verification errors are treated as request errors so the gateway does not switch accounts or cool the account on them.
- Kiro requests now record token usage and credits. Kiro does not send token counts, so input tokens are derived from its context-usage percentage and output tokens are estimated from the reply (logged as `estimate`). Credits come from Kiro's metering events.
- Added a MiniMax Code provider (`minimaxcode/`) with official OAuth device-code sign-in (PKCE S256), CN and global regions, the 10-style work-mode model catalog with a static fallback, streaming/non-streaming chat through the Anthropic Messages gateway, tool calling, and status-only quota display. Route with the `minimaxcode/` model prefix.
- Replaced placeholder provider icons with each product's official mark in the account picker: CodeArts (Huawei), Command Code, Devin, Kimi, Muse (Meta), QwenWork and Trae.

### 中文

- 账号页新增全量导出/导入：可把所有供应商的账号及配置导出为一个 JSON 文件，复制到另一台电脑后导入即可恢复。
- 导出文件包含登录凭证，请妥善保管。
- 一键签到改为服务端遍历所有符合条件的账号执行，不再受浏览器当前筛选、分页或本地时区判断影响。它会遵循“签到包含停用账号”的系统设置，并分别统计 `success`、`already`、`skipped`、`error`，不再把上游返回的 `skipped` 误判为失败。
- 自动签到不再把 `skipped` 当成当天已完成；这类尝试会在现有的 21:00 重试窗口中再试一次。
- 华为云码道改为仅使用积分模型目录：不再查询已下线的免费权益网关，也不再发送 `maas_type: benefit` 头。未知模型 ID 会在发送计费请求前本地拒绝，每日签到只领取服务端标记可领的活动。远程图片内联行为保持不变。
- 新增豆包工作（Doubao Work）供应商 `doubaowork`，把豆包工作订阅变成网关上一组 OpenAI 兼容模型，支持按账号的模型目录、额度与只读签到状态。
- 通过粘贴已登录 doubao.com 网页会话的 Cookie 添加账号，服务端在导入时校验。网关跑在无头环境，没有浏览器或客户端自动登录。
- 对话会把完整历史、工具定义和结构化输出要求编码成单条上游请求，并把回复转成 OpenAI 增量流；工具调用回复容忍 Markdown 围栏、前后解释文字和截断 JSON。
- 该路径暂不支持豆包工作图片（上传入口需要前端生成的签名），图片会以明确提示拒绝，而不是被静默丢弃。
- 签到状态只读：显示今天是否已签、连续天数，但绝不发领取请求——领取失败会消耗当天额度且无法补救。
- 风控/验证码错误按请求错误处理，网关不会因此切换账号或冷却账号。
- Kiro 请求现在会记录 token 用量和积分。Kiro 上游不返回 token 数，因此输入 token 由上下文占用百分比换算，输出 token 按回复内容估算（来源记为 `estimate`）。积分取自 Kiro 的计费事件。
- 新增 MiniMax Code 供应商（`minimaxcode/`）：使用官方 OAuth 设备码登录（PKCE S256），支持国内/国际站点、工作模式模型目录（含静态兜底）、通过 Anthropic Messages 网关的流式/非流式对话、工具调用和状态额度展示，可用 `minimaxcode/` 模型前缀指定路由。
- 将账号选择器中的占位图标替换为各产品的官方标识：CodeArts（华为）、Command Code、Devin、Kimi、Muse (Meta)、QwenWork 和 Trae。

## 0.7.39 - 2026-11-20

### English

- CodeArts vision requests now inline remote image URLs as base64 data URLs before the call, so clients that send signed object-storage links (for example a Qoder or WorkBuddy custom endpoint) no longer fail with `InferHub.ModelArts.81001.400 unsupported image url`. Downloaded images are cached briefly so replayed turns are not re-fetched.
- Add a configurable credit floor (`CLI2API_CREDIT_FLOOR`, default `0` = disabled) so accounts below the threshold are skipped for paid models while remaining eligible for free models.
- Allow a per-account `credit_floor` override in the account card (save an explicit `0` to disable the floor for that account; leave the override off to inherit the global floor) and through the management API.
- Only enforce the credit floor against quota snapshots reported in `credits`.
- Add an independent percent floor (`CLI2API_PERCENT_FLOOR`, default `0` = disabled, per-account `percent_floor`) for accounts whose quota is reported as a remaining percentage (Devin, Kimi, Zhipu). The two floors never compare across units; entitlement-pack and rate-limit-window accounts keep their existing scheduling behaviour.
- Reject invalid or negative floor values at startup instead of silently disabling the gate.
- Refresh imported Kiro OAuth credentials that omit an expiry when a refresh token is available. Use the profile lookup page size accepted by Kiro so account usage and model discovery can proceed with the renewed credential.
- Qoder check-in sends the activity page `Origin` / `Referer` headers alongside the desktop identity. The in-process PAT path had dropped them, which could make upstream return no daily credit campaign even when the activity was open.
- Global check-in retries the campaign list with the desktop COSY token when the OpenAPI bearer authenticates but exposes no claimable campaign.

### 中文

- 码道视觉请求现在会在调用前把远程图片 URL 内联为 base64 data URL，发送签名对象存储链接的客户端（如 Qoder / WorkBuddy 自定义端点）不再报 `InferHub.ModelArts.81001.400 unsupported image url`。已下载的图片会短暂缓存，重放的历史轮次不会重复下载。
- 新增可配置积分下限（`CLI2API_CREDIT_FLOOR`，默认 `0` 表示关闭）：积分低于阈值的账号不再调度计费模型，但仍可调度免费模型。
- 账号卡片与管理 API 支持按账号设置 `credit_floor`（填 0 表示显式关闭该账号保底；关闭覆盖则继承全局阈值）。
- 积分阈值只对以 `credits` 为单位上报的余额生效。
- 新增独立的百分比保底（`CLI2API_PERCENT_FLOOR`，默认 `0` 关闭；按账号 `percent_floor`），适用于以剩余百分比上报余额的账号（Devin、Kimi、智谱）；两种单位分别判断、互不做数值换算，权益包与速率窗口账号维持原有调度行为。
- 启动时会拒绝非法或负值配置，避免阈值校验被静默关闭。
- 导入的 Kiro OAuth 凭证缺少有效期但带有刷新令牌时，先换取新的访问令牌。按 Kiro 接受的分页大小查找 profile，以便后续读取会员额度和模型目录。
- Qoder 签到重新发送活动页需要的 `Origin` / `Referer` 头。进程内 PAT 路径之前漏掉这两个头，可能导致上游在活动开放时也不返回每日积分活动。
- 国际版在 OpenAPI token 能鉴权但拿不到可领活动时，会再用桌面 COSY token 重试活动列表。

## 0.7.38 - 2026-11-19

### English

- Align Kiro's Anthropic Messages tool flow with native `tool_result`, parallel-call, profile discovery, and current IDE fingerprint behavior; unsupported Anthropic server-search tools now fail clearly instead of being misreported as client tools.
- Kiro now keeps following the upstream model cursor, deduplicates pages, and adds the documented Sonnet 4.6 and GPT 5.6 Sol/Terra model IDs when a short upstream page omits them.
- The console model API and per-account model view support optional pagination while keeping the complete-list response compatible with existing clients.

### 中文

- 对齐 Kiro 的 Anthropic Messages 工具链，支持原生 `tool_result`、并行调用、profile 发现和当前 IDE 指纹；暂不支持的 Anthropic 服务端搜索工具会明确报错，不再伪装成客户端工具。
- Kiro 现在会继续跟随上游模型游标并去重；上游单页过短时，会补充文档中明确的 Sonnet 4.6、GPT 5.6 Sol 和 GPT 5.6 Terra 模型 ID。
- 控制台模型 API 和账号模型视图支持可选分页，同时保留旧客户端使用的完整列表响应。

## 0.7.37 - 2026-11-19

### English

- Kiro model refresh waits for the current stable IDE version before listing models, so an older advertised build no longer hides models.
- A Kiro account shows its plan (Pro, Pro+, Power) on the quota row after credits refresh.
- The Kiro model list follows the full upstream catalog instead of falling back to four models when a page fails.

### 中文

- Kiro 刷新模型时会先用当前稳定版 IDE 版本再拉取，旧版本号不再把模型藏起来。
- Kiro 账号在刷新额度后，会在额度行显示会员类型（Pro、Pro+、Power）。
- Kiro 的模型列表会跟完上游目录，某一页失败时不再退回只有四个模型。

## 0.7.36 - 2026-11-19

### English

- Importing a Kiro credential JSON, from the add-account form or the accounts-page batch import, recognizes Builder ID, Identity Center, social, and `ksk_` shapes, including an `accounts` list, and stores each account in the region the file names.

### 中文

- 添加账号里的 JSON 导入和账号页的批量导入都会识别 Kiro 的 Builder ID、Identity Center、社交登录和 `ksk_` 格式，包括 `accounts` 列表，并把每个账号建在文件写明的地区。

## 0.7.35 - 2026-11-18

### English

- A disabled account's refresh button now re-reads its live status and quota instead of failing with `account is not running`, and refreshing never puts the account back into request routing.
- A refresh that fails now shows an error toast with the reason; the account card and "Refresh credits" no longer report success for a failed refresh.
- Add an experimental Kiro provider. Sign in with a Builder ID device code, an Identity Center portal, a one-time SSO bearer, or Microsoft enterprise SSO, or paste an existing credential or a ksk_ key. Account credits come from Kiro usage, including an enabled overage allowance, and chat follows the account's CreateResponse or legacy path, including tools, images, and tool_choice. Unpaired tool history is narrated, leaked tool markup is recovered, and web_search is sent as Kiro's webSearch.
- Fixed cache visibility for Trae/SOLO CN across Responses, Chat Completions, and Messages by recognizing additional upstream cache-token fields and emitting protocol-correct usage fields.
- WorkBuddy tool schemas no longer fail upstream with code 11129 when a client sends numeric or boolean constraints as strings. Unparseable values are dropped; a schema that is already valid is left unchanged. Trae applies the same correction before its parameters are sent as text.

### 中文

- 停用账号的刷新按钮现在会重新读取实时状态和额度，不再报 `account is not running`，并且刷新不会把账号重新放进请求调度。
- 刷新失败时会弹出带原因的错误提示；账号卡片和「刷新积分」不会再在刷新失败时显示成功。
- 新增实验性的 Kiro 供应商。可用 Builder ID 设备码、Identity Center 门户、一次性 SSO bearer 或 Microsoft 企业 SSO 登录，也可以粘贴已有凭证或 ksk_ 密钥。账号额度读取 Kiro 用量，包含已开启的超额额度。聊天按账号走 CreateResponse 或旧接口，并带上工具、图片和 tool_choice。不成对的工具历史会改写成叙述，正文里泄漏的工具标记会还原成调用，web_search 会按 Kiro 的 webSearch 发送。
- 修复 Trae/SOLO 国内版在 Responses、Chat Completions 和 Messages 协议中的缓存可见性：识别更多上游缓存 token 字段，并按各协议正确输出 usage 字段。
- WorkBuddy 的工具 schema 不再因为客户端把数字或布尔约束写成字符串而被上游以 code 11129 拒绝。无法解析的值会被去掉；本来就合法的 schema 保持不变。Trae 在把 parameters 转成文本发出之前做同样的纠正。

## 0.7.34 - 2026-11-16

### English

- `CLI2API_MSGSTAT_SHARDS` no longer replaces content-seed session affinity. It only pins a request that has no conversation id and no user message, so distinct chats that share a system prefix stay on their own accounts.
- `CLI2API_AFFINITY_DEBUG` now logs upstream prompt and cache-token hits for `/v1/messages` and `/v1/responses` as well as `/v1/chat/completions`.
- WorkBuddy WAF fingerprint detection now scans structured message content, including raw JSON and nested objects, so a fingerprint outside a plain string is still rewritten.
- Client API keys can now cap how many `/v1` chats they run at once. Set it when creating or editing a key; 0 means no limit. A request past the cap returns HTTP 429. Existing keys stay unlimited.
- Recognise client conversation ids from headers and body metadata aliases (`X-Conversation-Id`, `X-Session-Id`, `X-Thread-Id`, `conversation_id`, `conversationId`, `metadata.*`, ...), so chat turns stay on one account and keep the upstream prompt cache warm instead of rotating through the pool.
- Add opt-in `CLI2API_MSGSTAT_SHARDS` to bound one-shot Messages calls to a small, stable set of accounts per (API key, model, system prefix, tools), matching `WB_MSGSTAT_SHARDS` in workbuddy2api-hub.
- Add opt-in `CLI2API_AFFINITY_DEBUG` diagnostics that separate route-level session affinity from real upstream cache-token hits, including prompt/cache tokens and hit rate.
- Rectify historical Anthropic `thinking` / `redacted_thinking` blocks and stale signatures on `/v1/messages` (cc-switch-style minimal cleanup) so OpenAI-compatible upstreams no longer receive invalid signed blocks. Disable with `CLI2API_THINKING_RECTIFIER=off`.
- Skip WAF fingerprint regexes for request bodies with no known trigger, avoiding unnecessary per-request CPU work on large histories and keeping cached prefixes stable.
- A check-in that the upstream marks as skipped (the activity is closed, not started, or already ended) now shows "Activity unavailable" on the account card instead of a green success. A one-click "check in all" run counts those accounts as failed in the summary.
- Codex requests present the official stable CLI identity, `codex_cli_rs/0.169.0`.
- Honor the OpenAI-compatible `thinking:{"type":"disabled"}` off switch on WorkBuddy and Qoder chat requests, so extraction calls no longer emit reasoning tokens on WorkBuddy.
- Reasoning effort levels remain catalog-driven; disabling thinking is a separate switch and does not change level clamping.
- Trae is intentionally unchanged: its upstream catalog advertises no `none` reasoning option for reasoning models, and every known disable signal still produces reasoning tokens.
- `/v1/models` now hides a model once every account the API key can reach has left it out of its selected models. A model stays listed while any reachable account still serves it.
- Add a model-cooldown button to every account card. It opens an inline list of models currently in cooldown with a live remaining-time countdown, and shows an empty state when nothing is cooling down.

- Show per-account check-in feedback after a one-click "check in all" run, not only after a single-account check-in. Each card reports success, already checked in, or the raw upstream error with a copy button.

- Remove `baseUrl` and `ignoreDeprecations` from the frontend TypeScript config so the console type-checks under both the workspace TypeScript 6.0 and the globally installed 5.9.
- Qoder token (PAT) accounts now refresh their status and credits like browser-login accounts. The in-process account had no online probe, so "Refresh credits", opening the Accounts page, and the background sweep never re-read the upstream quota and the card showed a number that never moved. It now probes the live session and pulls `/api/v2/quota/usage` synchronously on a manual refresh (surfacing the error instead of a stale number), and the cached snapshot keeps its real fetch time instead of restamping "now". Quota buckets now follow the same rules as the browser path (an unusable organization package no longer inflates the balance). Token accounts also record their credential type (`pat`) and gateway uid, so the UID and export entry appear as they do for a browser login.
- Restore the Qoder context-window control for PAT / token sign-in. Accounts added with a token read `/model/list` in-process, where the selectable windows live in a nested `context_config` object (`200K` / `400K` / `1M`, one tier marked default). The parser only knew the worker's flattened `default_context_window` / `available_context_windows` keys, so every token account lost the "default → larger" switch and the console could not change its context size. The adapter now reads `context_config` too, so token and browser sessions show the same window and switch. Chat requests also send the official `parameters.contextWindow` field alongside the existing `context_length`.
- Qoder upstream model-level queue rejections (business code 10605 / `RESOURCE_LIMIT`) are now reported as `429 rate_limited` with the upstream `retry_after` hint instead of the misleading `upstream_empty` ("context overflow / silent reject"). The gateway detects the queued rejection inside an HTTP 200 SSE frame, keeps the account healthy (no cooldown, no failover) because the queue applies to every account, and relays the retry hint on both streaming and buffered chat so clients back off correctly.
- A session bound to a provider whose accounts are all at their concurrency limit now schedules on another provider that still has a free slot, instead of returning rate limit.
- Trae and Qoder chats now reuse one upstream session across the turns of a conversation, so a repeated prefix can hit the prompt cache instead of being billed in full on every turn. A request with no session still gets a fresh id.
- Qoder chat now presents client version 1.1.81 and names the model on the request the upstream uses for billing, so a model is no longer charged as auto.
- Qoder parallel tool calls stay separate when the upstream repeats the same index. Split arguments of one call still join back together.

### 中文

- `CLI2API_MSGSTAT_SHARDS` 不再覆盖内容指纹会话粘性。它只钉住没有会话 ID、也没有用户消息的请求，共用同一段 system 前缀的不同对话仍各自留在自己的账号上。
- `CLI2API_AFFINITY_DEBUG` 现在也会为 `/v1/messages` 和 `/v1/responses` 记录上游 prompt 与缓存 token 命中，不再只覆盖 `/v1/chat/completions`。
- WorkBuddy WAF 指纹检测现在会扫描结构化消息内容，包括原始 JSON 和嵌套对象，纯字符串之外的指纹也会被改写。
- 客户端 API 密钥现在可以限制同时进行的 `/v1` 对话数。创建或编辑密钥时设置，0 表示不限制。超出上限的请求返回 HTTP 429。已有密钥保持不限制。
- 支持从请求头和 body 元数据别名识别会话 ID（`X-Conversation-Id`、`X-Session-Id`、`X-Thread-Id`、`conversation_id`、`conversationId`、`metadata.*` 等），让同一对话固定在同一账号上，避免轮转导致上游 prompt 缓存失效。
- 新增可选 `CLI2API_MSGSTAT_SHARDS`，按（API Key、模型、system 前缀、tools）把单发 Messages 请求收敛到少量固定账号，对齐 workbuddy2api-hub 的 `WB_MSGSTAT_SHARDS`。
- 新增可选 `CLI2API_AFFINITY_DEBUG` 诊断日志，把「路由级会话亲和」与「上游真实缓存 token 命中」分开记录，包含 prompt/cache tokens 与命中率。
- `/v1/messages` 入站按 cc-switch 思路最小清理历史 `thinking` / `redacted_thinking` 块和失效签名，避免把无效签名转发给 OpenAI 兼容上游；可用 `CLI2API_THINKING_RECTIFIER=off` 关闭。
- 对不含任何已知指纹的请求体跳过 WAF 正则清洗，减少长历史请求的 CPU 开销，并避免清洗改动缓存前缀。
- 上游返回跳过的签到（活动未开放、未开始或已结束）现在在账号卡片上显示「活动未开放」，不再显示绿色成功。一键签到的汇总也会把这些账号计入失败。
- Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.169.0`。
- WorkBuddy 与 Qoder 的聊天请求现在支持 OpenAI 兼容的 `thinking:{"type":"disabled"}` 关闭思考开关，WorkBuddy 抽取类请求不再产生思考内容。
- 推理强度仍由模型 catalog 决定；关闭思考是独立开关，不改变强度档位的钳制规则。
- Trae 有意不改动：其上游 catalog 对推理模型不提供 `none` 档，实测所有已知关闭信号仍会产生思考内容。
- `/v1/models` 会在 API key 能用到的每个账号都没把它选进可用模型时，不再列出这个模型。只要还有一个可用账号能接，它就继续显示。
- 每个账号卡片新增「模型冷却」按钮，点开可在卡片内查看当前处于冷却中的模型及实时剩余时间；没有模型冷却时显示空状态。

- 一键签到后每个账号卡片也会显示签到反馈（成功 / 已签到 / 失败并展示上游原始错误及复制按钮），此前只有单账号签到才有反馈。

- 移除前端 TypeScript 配置中的 `baseUrl` 与 `ignoreDeprecations`，让工作区 TypeScript 6.0 和全局 5.9 都能通过类型检查。
- Qoder token（PAT）账号现在会像浏览器登录账号一样刷新状态和积分。进程内账号原本没有任何在线探测，导致「刷新积分」、进入账号页以及后台巡检都不会重新拉取上游额度，卡片上的数字一直不变。现在会探测实时会话，并在手动刷新时同步拉取 `/api/v2/quota/usage`（失败时返回错误而不是保留旧数字），缓存快照也会保留真实的抓取时间而不再每次都写成「当前时间」。额度分桶的合并规则也与浏览器登录路径保持一致（不可用的组织资源包不再虚增余额）。token 账号还会记录凭据类型（`pat`）和网关 uid，因此 UID 与导出入口会和浏览器登录一致。
- 修复 token（PAT）登录的 Qoder 账号无法调整上下文窗口。token 账号在进程内直接读取 `/model/list`，可选窗口放在嵌套的 `context_config` 里（`200K` / `400K` / `1M`，其中一档标记为默认），而解析器只认识 worker 展平后的 `default_context_window` / `available_context_windows`，因此每个 token 账号都丢了「默认档 → 更大档」开关，控制台无法修改上下文。适配层现在同时读取 `context_config`，token 登录与浏览器登录显示一致的窗口和开关。聊天请求也会在原有 `context_length` 之外补发官方客户端使用的 `parameters.contextWindow`。
- Qoder 上游的模型级排队拒绝（业务码 10605 / `RESOURCE_LIMIT`）现在会正确报告为 `429 rate_limited` 并透传上游的 `retry_after` 提示，而不再误报成 `upstream_empty`（"上下文溢出 / 静默拒绝"）。网关会从 HTTP 200 的 SSE 帧中识别这种排队拒绝；由于队列对所有账号一视同仁，网关不会因此冷却或切换账号，并在流式与缓冲式聊天中都保留重试提示，让客户端正确退避。
- 会话绑定的提供商账号并发已满时，请求会改派到仍有空闲槽位的其他提供商，而不再直接返回速率限制。
- Trae 和 Qoder 的同一段对话现在会复用同一个上游会话，重复的前缀可以命中提示缓存，而不再是每一轮都按全价计费。没有会话的请求仍会使用新的 id。
- Qoder 对话现在以 1.1.81 的客户端版本出站，并在上游用来记账的字段里带上模型名，模型不再被记成 auto。
- Qoder 的并行工具调用在上游重复同一个序号时仍会分开。同一次调用拆开的参数仍会拼回去。

## 0.7.33 - 2026-11-13

### English

- Check in all no longer fails silently when the reported server timezone is not a name Intl accepts. An invalid zone falls back to the browser zone, and a failure shows an error instead of leaving the button idle.
- The sidebar in-flight count no longer polls `/api/live` on every page. That poll stays on the overview, which is the page that renders it.

### 中文

- 一键签到不再因为上报的服务器时区不是 Intl 接受的名字而静默失败。非法时区会退回浏览器时区，失败时会显示错误，而不是按钮毫无反应。
- 侧栏的并发数不再在每个页面轮询 `/api/live`。这个轮询只留在真正渲染它的概览页。

## 0.7.32 - 2026-11-13

### English

- Console: Check in all shows its progress as soon as you click it, and says so when every account is already checked in today.
- Fix: WorkBuddy keeps one upstream conversation id for the turns of a chat, so a repeated prefix can hit the prompt cache instead of being billed again on every turn.

### 中文

- 控制台：一键签到点击后立即显示进度，今天已全部签到时也会给出提示。
- 修复：WorkBuddy 在一段对话的各轮里复用同一个上游会话 id，重复的前缀可以命中提示词缓存，而不是每轮都按未缓存重新计费。

## 0.7.31 - 2026-11-12

### English

- Console: the account card shows the result of a check-in. Success is a green check, already checked in is a yellow circle, and a failure is a red cross with the upstream error. A long error is shortened on the card and can be copied in full. The notice goes away after three seconds. Opening the accounts page, and every manual, one-click, or scheduled check-in, refreshes the account's quota from upstream.
- Fix: Qoder check-in sends the claim again when a credit grant is still inside its window, instead of trusting a claimed row from a previous day. A replay stays already checked in, and a new claim records today's credits. A result of granted or success counts as collected. The legacy worker check-in now reports the same desktop version as the in-process check-in.
- Fix: WorkBuddy keeps the declared tools when a request sets tool choice to none. Dropping them made a long session invent the next call.
- Fix: Devin's last MCP retry keeps the tools the client declared and drops their descriptions. It no longer substitutes Codex tools the client cannot run, and it returns the original denial when no declared tools remain.
- Behavior: Codex requests present the official stable CLI identity, `codex_cli_rs/0.167.2`. A request that selects the priority or ultrafast tier also says so on the routing hint.
- Behavior: quota snapshots no longer mark an account exhausted from a partial read. WorkBuddy fills a missing used count from the pack size and raises the total when the account dosage is larger, but an empty pack list stays unknown. Command Code shows the upstream 5-hour and weekly windows, and a spent 5-hour window does not block the account while the weekly window has credits. A failed Codex usage probe keeps the windows last reported by a chat response. A ChatGPT sign-in has no usage probe and does not replay an old window.

### 中文

- 控制台：账号卡片会显示签到结果。成功是绿色对勾，今日已签到是黄色圆圈，失败是红色叉号并带上游错误。过长的错误会在卡片上截断，完整内容可以复制。提示三秒后消失。进入账号页，以及每次手动、一键或定时签到之后，都会重新拉取该账号的上游额度。
- 修复：Qoder 签到在积分活动仍处于窗口内时会重新领取，不再把前一天留下的已领取记录当成今日已签到。幂等回放仍记为已签到，新的领取记为今日到账。结果为 granted 或 success 时也记为已领取。旧的 worker 签到现在与进程内签到使用同一个桌面版本。
- 修复：WorkBuddy 在请求指定不使用工具时会保留已声明的工具。以前把工具删掉后，长会话会自己编造下一次调用。
- 修复：Devin 最后一次 MCP 重试会保留客户端声明的工具，并去掉工具描述。它不再换成客户端无法执行的 Codex 工具；如果没有声明任何工具，就返回原来的拒绝。
- 行为变化：Codex 请求使用官方稳定版 CLI 身份 `codex_cli_rs/0.167.2`。请求选择了 priority 或 ultrafast 档位时，路由提示里也会带上这个档位。
- 行为变化：额度快照不再因为一次不完整的读取把账号判成额度耗尽。WorkBuddy 会用包大小补上缺失的已用数，并在账号总量更大时抬高总量，但包列表为空时保持未知。Command Code 显示上游的 5 小时和每周窗口，5 小时窗口用完时，只要每周窗口还有额度，账号就不会被挡住。Codex 用量探测失败时保留上一次聊天响应记下的窗口。ChatGPT 登录没有用量探测，不再把旧窗口当成当前额度。

## 0.7.30 - 2026-11-11

### English

- Behavior: an account that runs out of quota is cooled down until the next local midnight and the request moves to another account. The response stays `insufficient_quota` only when every account that can serve the model is exhausted, and it then says `all accounts that can serve <model> are on quota cooldown`.
- Behavior: WorkBuddy chat now identifies as CodeBuddy CLI 2.168.2. Requests send that version, the official CLI's OpenAI SDK fingerprint, and `cache_retention: long` when the caller did not set one. `X-Session-ID` and `X-Product-Version` are no longer sent; `X-Root-Request-ID`, `X-Agent-Purpose`, and `X-Agent-Runtime` are. The international desktop catalog identity moves to 5.9.4 (bundled CLI 2.165.0); the CN desktop identity is unchanged.
- Console: accounts can be checked in together from one control. Enabled accounts that support check-in are included; accounts already checked in today are skipped, and one failure does not stop the rest. Accounts are checked one at a time with a pause between them. A cooldown whose deadline has passed is shown as ready instead of staying on cooling.
- Fix: Qoder daily check-in no longer stops after the first claim. Campaign requests no longer send the derived machine-identity headers that hide the daily credit campaign, an empty campaign list is retried, and a same-person already-claimed response counts as checked in today instead of a failure.
- Fix: a gzip request body that inflates past the decompressed size limit is rejected with `request body too large` (413) instead of being silently truncated into a JSON syntax error. Body-decoding failures on `POST /v1/messages` keep the Anthropic error envelope. A streaming heartbeat that commits its SSE headers early still sends `X-CLI2API-Account`, `X-Qoder-Account`, and `X-CLI2API-Provider`, and a client disconnect during that wait is recorded as canceled rather than a normal stream open.
- Fix: a client disconnect while the gateway is still waiting for the first upstream event is reported as a cancellation. It no longer counts as a successful response or clears the account's cooldown. An upstream 200 whose stream closes before the first event fails over to another account instead of being recorded as a success.
- Fix: WorkBuddy request-body sanitization strips Claude Code billing attribution headers (`x-anthropic-billing-header` and `x-anthropic-billing-hdr`). Those reserved keys used to go upstream as-is and were rejected with 400 / 11128. A system message that is only that header is dropped, and a leading system prompt is restored when needed so the empty text does not trigger 400 / 11151.

### 中文

- 行为变化：单个账号额度耗尽时会冷却到本地时间次日零点，请求改由其他账号承接。只有当所有能服务该模型的账号都耗尽时，响应才保持 `insufficient_quota`，文案为「all accounts that can serve <model> are on quota cooldown」。
- 行为变化：WorkBuddy 对话身份对齐到 CodeBuddy CLI 2.168.2。请求现在发送该版本号、官方 CLI 的 OpenAI SDK 指纹，并在调用方未指定时补上 `cache_retention: long`。不再发送 `X-Session-ID` 与 `X-Product-Version`，改为发送 `X-Root-Request-ID`、`X-Agent-Purpose` 与 `X-Agent-Runtime`。国际版桌面目录身份升到 5.9.4（内置 CLI 2.165.0），CN 桌面身份不变。
- 控制台：账号页可以一键签到。已启用且支持签到的账号会一起处理；今天已经签到的会跳过，单个失败不会中断其余账号。账号逐个签到，两次之间留有间隔。冷却截止时间已过的账号显示为就绪，不再一直停在冷却中。
- 修复：Qoder 每日签到不再只在第一次成功。活动请求不再发送会把每日积分活动隐藏掉的派生机器身份头；活动列表为空时会重试；同一身份今天已经领过时记为今日已签到，不再当成失败。
- 修复：gzip 请求体解压超过上限时直接拒绝并返回「request body too large」（413），不再静默截断后被当成 JSON 语法错误。`POST /v1/messages` 的请求体解码失败保持 Anthropic 错误格式。流式心跳在提前提交 SSE 响应头时仍会带上 `X-CLI2API-Account`、`X-Qoder-Account` 与 `X-CLI2API-Provider`；客户端在这段等待中断开时记为取消，不再记成一次正常开流。
- 修复：网关还在等上游第一个事件时客户端断开，现在记为取消，不再算作成功响应，也不会清掉该账号已有的冷却。上游回了 200 但在第一个事件前就关闭的流会换到其他账号，不再记成一次成功。
- 修复：WorkBuddy 请求体清洗会去掉 Claude Code 的计费归因头（`x-anthropic-billing-header` 与 `x-anthropic-billing-hdr`）。这两个保留键原先会原样出站，上游直接回 400 / 11128。若整条 system 消息只剩该头，会丢弃该消息，并在需要时补回一条 leading system，避免空文本触发 400 / 11151。

## 0.7.29 - 2026-11-10

### English

- Expired account cooldowns no longer keep showing as cooling in the console: the account view derives the status from the cooldown deadline and clears the stale last error.
- WorkBuddy international desktop identity bumps to WorkBuddy/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0 (hub v2.0.6). The official CLI chat User-Agent stays on CLI/2.161.0; domestic desktop stays 5.8.3 / CLI 2.161.0.

### 中文

- 账号冷却到期后不再一直显示“冷却中”：控制台现在按冷却截止时间判断状态，并清掉上一次的错误文案。
- WorkBuddy 国际版桌面身份对齐到 WorkBuddy/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0（hub v2.0.6）。官方 CLI 对话 User-Agent 仍为 CLI/2.161.0；国内桌面维持 5.8.3 / CLI 2.161.0。

## 0.7.28 - 2026-11-08

### English

- With the cross-provider model pool disabled, the model list endpoints (`/api/models` and `/v1/models`) now serve provider-prefixed model IDs, matching what the gateway accepts; previously the lists still showed bare IDs that every request using them would get rejected with `provider_prefix_required`, breaking the console access page and OpenAI-compatible clients.
- Fix Codex quota refresh: the usage probe now calls the backend-api `/wham/usage` endpoint instead of the chat-prefixed `/codex/wham/usage` path, which answers with the Cloudflare 403 interstitial. An account whose last snapshot says "exhausted" refreshes its windows again instead of staying quota-blocked on stale numbers, and a probe failure with no cached windows is reported instead of silently ignored.
- `POST /v1/chat/completions`, `/v1/messages` and `/v1/responses` accept `Content-Encoding: gzip` request bodies (`x-gzip` is accepted as its legacy alias). A long conversation compresses roughly 100-300x, which matters when the caller reaches the gateway through a proxy with a fixed response budget: uploading a multi-megabyte body can consume that budget before the origin starts working, and no server-side streaming can recover a request whose body never arrived. Decompressed size is bounded independently of the compressed size so a small gzip body cannot expand without limit. Requests without the header are read exactly as before, and an encoding the gateway cannot decode answers 415 with the encoding named instead of a JSON syntax error.
- Add the upstream prompt-cache marker (ephemeral `cache_control`) to Qoder chat requests, so repeated context prefixes hit the gateway's prompt cache. Qoder CN accounts previously paid uncached rates for the full context on every call.
- Bound the buffered (non-stream) Qoder chat path with the same upstream first-byte deadline as streaming: a black-holed gateway connection now fails over within the configured TTFB window instead of hanging until the kernel TCP timeout.
- Qoder recovers fake-XML `<tool_call>…</tool_call>` content echoes into structured `tool_calls` (hub #140 / e6e7622), including stream hold, and repairs mangled tool-argument JSON before fail-closed (hub 70ba58b args path only).
- Qoder treats provider `Image conversion timeout` as a same-account, one-shot retry without cooling or rotating the account (hub v1.8.0 / cdd95ef); after the bounded retry the executor still does not fail over.
- Request-log retention no longer deletes the only copy of the usage history. `request_logs` is both the per-request detail log and the table every aggregate reads (Usage page, Cost panel, traffic chart), so the old single age-based `DELETE` erased the totals for a day at the same moment it erased that day's detail — and there is no rollup table to reconstruct them. Retention is now two stages: past `CLI2API_LOG_RETENTION_DAYS` a row keeps every column the aggregates touch (status, stream, model, account, API key, provider, tokens, cache, credits, latency, TTFB, `error_kind`) and loses only what the detail drill-down reads (child rows, error text, message roles, reasoning, routing, `finished_at`); past `CLI2API_LOG_TOTALS_RETENTION_DAYS` (default 730) the row is deleted. The Usage and Cost numbers therefore stay exact rather than approximated, and the file still stops growing because the child tables were ~90% of its bytes.
- `CLI2API_LOG_MAX_ROWS` now counts only rows that still carry detail. Totals-only rows are not subject to it, so raising the retention window is no longer silently undone by the row cap deleting the oldest rows first.
- The Usage **Cost** panel window follows `CLI2API_LOG_TOTALS_RETENTION_DAYS` instead of the detail window, so a raised retention is actually visible there.
- `GET /api/logs/requests` and `/api/logs/requests/<id>` gain `detail_expired`, so a console can tell "this request has no attempts recorded" apart from "this request's detail was cleared by retention".
- Streaming chat now heartbeats while it waits for the upstream response head: after `CLI2API_STREAM_HEARTBEAT_AFTER_MS` (default 20s) the gateway commits SSE headers and emits `: keepalive` comment frames every `CLI2API_STREAM_HEARTBEAT_INTERVAL_MS` (default 10s) until the real stream starts. A reverse proxy with a fixed response budget (Cloudflare's 120s Proxy Read Timeout, which is Enterprise-only to raise) no longer aborts a healthy turn whose prompt is slow to upload or whose prefill runs long. Fast failures keep returning their real HTTP status, because the headers are only committed once the attempt proves slow; a failure after that point is reported as an in-stream error event instead.
- Trae model catalog now declares `Capabilities.Images` from the measured vision table (#465): 16 vision-capable models expose `supports_images`, while `DeepSeek-V4-Pro-Official` and the two unverified models stay unmarked.
- Trae CN check-in no longer fails with 9074 on accounts added through the login flow: freshly generated device ids are 15 digits, the shape the claim gate accepts; 16-digit ids are refused with the misleading "too many users" message while the read-only status endpoint accepts any value.

### 中文

- 关闭跨 Provider 模型池后，模型列表接口（`/api/models` 与 `/v1/models`）现在返回带 Provider 前缀的模型 ID，与网关校验保持一致；此前列表仍是裸 ID，按列表选择的请求都会被 `provider_prefix_required` 拒绝，导致控制台接入与调试页面及 OpenAI 兼容客户端不可用。
- 修复 Codex 额度刷新：用量探测改走 backend-api 的 `/wham/usage`，不再请求聊天前缀下的 `/codex/wham/usage`（那里返回的是 Cloudflare 403 拦截页）。上次快照显示「额度耗尽」的账号现在会重新拉取窗口数据，不再一直卡在过期数字上；探测失败且没有缓存窗口时会如实报错，而不是静默忽略。
- `POST /v1/chat/completions`、`/v1/messages` 与 `/v1/responses` 支持 `Content-Encoding: gzip` 请求体（`x-gzip` 作为旧别名一并接受）。长对话压缩比约 100-300 倍，这在客户端经由带固定响应预算的反向代理访问网关时很关键：上传几 MB 的请求体就可能耗尽该预算，而这部分时间服务端再怎么流式输出也救不回来。解压后的大小独立于压缩后大小单独限流，避免小体积 gzip 体无限膨胀。不带该头的请求读取方式完全不变；网关无法解码的编码返回 415 并指明编码名，而不是抛一个 JSON 语法错误。
- Qoder 聊天请求现在会携带上游提示缓存标记（ephemeral `cache_control`），重复的上下文前缀将命中网关提示缓存。此前 Qoder CN 账号每次调用都按未缓存全价计费整个上下文。
- 非流式 Qoder 聊天路径现在与流式路径共用上游首字节超时：网关连接被静默黑洞时，会在配置的 TTFB 窗口内切换账号，而不是挂到内核 TCP 超时。
- Qoder 将伪 XML `<tool_call>…</tool_call>` 正文回声还原为结构化 `tool_calls`（对齐 hub #140 / e6e7622，含流式暂存），并在 fail-closed 前尽量修复损坏的工具参数 JSON（只跟 hub 70ba58b 的坏参数修复，不含首字 504 换号）。
- Qoder 对上游 `Image conversion timeout` 在同账号做一次有界重试，不冷却、不换号（对齐 hub v1.8.0 / cdd95ef）；有界重试用尽后执行层仍不因此 fail over。
- 请求日志保留不再删掉用量历史的唯一副本。`request_logs` 既是逐请求明细，也是所有聚合查询（用量页、费用面板、流量图）读取的表，原来的单段按龄 `DELETE` 在删掉某天明细的同时把那天的汇总一起抹掉，而库里没有任何汇总表可以重建。现在保留分两段：超过 `CLI2API_LOG_RETENTION_DAYS` 的行保留全部聚合列（状态、stream、模型、账号、API key、渠道、tokens、缓存、积分、延迟、TTFB、`error_kind`），只清掉明细视图才读的内容（子表行、错误文本、消息角色、推理等级、routing、`finished_at`）；超过 `CLI2API_LOG_TOTALS_RETENTION_DAYS`（默认 730 天）才删除整行。因此用量与费用数字保持精确而非近似，文件也不会无限增长——原先子表占了约九成体积。
- `CLI2API_LOG_MAX_ROWS` 现在只统计仍带明细的行。只剩汇总的行不计入，所以调大保留期不会再被行数上限按「最老的先删」悄悄抵消。
- 用量页「费用」选项卡的时间范围改为跟随 `CLI2API_LOG_TOTALS_RETENTION_DAYS`，而不是明细保留期，调大保留期后该面板才真正看得到更早的历史。
- `GET /api/logs/requests` 与 `/api/logs/requests/<id>` 新增 `detail_expired` 字段，控制台可以区分「这次请求本来就没记录 attempt」和「这次请求的明细已被保留策略清理」。
- 流式对话在等待上游响应头期间开始发心跳：超过 `CLI2API_STREAM_HEARTBEAT_AFTER_MS`（默认 20s）后先提交 SSE 响应头，并按 `CLI2API_STREAM_HEARTBEAT_INTERVAL_MS`（默认 10s）持续发送 `: keepalive` 注释帧，直到真实流开始。这样带固定响应预算的反向代理（Cloudflare 的 120s Proxy Read Timeout，非 Enterprise 不可调）就不会因为上传慢或 prefill 久而掐断一个正常请求。快速失败仍然返回真实 HTTP 状态码——只有确认这次尝试确实慢的时候才提前提交响应头；提交之后的失败改为流内 error 事件。
- Trae 模型目录按实测识图表（#465）声明 `Capabilities.Images`：16 个可看图模型会暴露 `supports_images`，`DeepSeek-V4-Pro-Official` 与两个未验证模型保持未标记。
- Trae CN 签到不再对登录流程添加的账号报 9074：新生成的设备号为 15 位，即领取接口放行的形态；16 位号会被「当前参与用户太多」这一误导性文案拒绝，而只读的状态接口对设备号不校验。

## 0.7.27 - 2026-11-03

### English

- Accounts batch-import confirm dialog is wider (`md` / ~32rem) with slightly roomier padding so the provider card, region toggle, and actions are less cramped.
- CodeArts (码道) console credential import works again: the adapter exposes its importer where the console looks for it, so pasting a `codearts-oauth-v1` credential no longer answers `unsupported_format`.
- CodeArts chat now sends WorkBuddy tip `28527f4` / hub #723 session headers after signing: account-stable `x-ot-session-id` and `user-session-id`, plus a fresh `x-ot-trace-id` per request (kept out of SignedHeaders), so Huawei no longer treats every call as a new concurrent session.
- Codex model catalog adds `gpt-6.1-terra` (GPT-6.1 Terra) from the upstream client / CLIProxyAPI list, with the same slim fields as sibling `gpt-6.1-sol`.
- Request-log retention no longer leaves orphan rows in `request_attempts`, `request_usage_details`, and `request_stream_diagnostics`: the purge deletes child rows in the same transaction instead of relying on `ON DELETE CASCADE`, which was inert on any connection opened without `PRAGMA foreign_keys`.
- `PRAGMA foreign_keys` now travels in the SQLite DSN, so every connection the pool opens enforces the declared cascades instead of only the one that ran the startup `Exec`.
- The Usage **Cost** tab window follows `CLI2API_LOG_RETENTION_DAYS` instead of a hard-coded 7 days, so raising retention makes the older cost history readable.

### 中文

- 账号批量导入确认弹窗加宽（`md` / 约 32rem），内边距略增，提供商卡片、区域切换与操作按钮不再显得挤。
- 码道（CodeArts）控制台「导入凭证」恢复正常：适配器按控制台查找的位置暴露导入器，粘贴 `codearts-oauth-v1` 凭证不再返回 `unsupported_format`。
- 码道（CodeArts）聊天在签名之后补发 WorkBuddy tip `28527f4` / hub #723 会话头：账号级稳定的 `x-ot-session-id` 与 `user-session-id`，以及每请求新的 `x-ot-trace-id`（不进入 SignedHeaders），避免华为云把每次请求都当成新建并发会话。
- Codex 模型目录新增上游客户端 / CLIProxyAPI 列表中的 `gpt-6.1-terra`（GPT-6.1 Terra），字段结构与同代 `gpt-6.1-sol` 一致。
- 请求日志清理不再在 `request_attempts`、`request_usage_details`、`request_stream_diagnostics` 里留下孤儿行：清理改为在同一事务里显式删除子表行，不再依赖 `ON DELETE CASCADE`——该级联在任何未设置 `PRAGMA foreign_keys` 的连接上都不生效。
- `PRAGMA foreign_keys` 改为写进 SQLite DSN，连接池新开的每条连接都遵守已声明的级联，而不只是启动时执行过 `Exec` 的那一条。
- 用量页「费用」选项卡的时间范围跟随 `CLI2API_LOG_RETENTION_DAYS`，不再写死 7 天；调大保留期后能看到更早的费用历史。

## 0.7.26 - 2026-10-31

### English

- 1. Codex outbound cloaking User-Agent bumps to official stable `0.166.0` (`rust-v0.166.0`); CPA pin stays at 0.154.
- 2. Login page left panel plays the live in-flight demo (slower than Overview) instead of the static title; Access chat empty state, assistant provider marks, and copy control align with the rest of the console.
- 3. Experimental Huawei Cloud CodeArts Agent (码道) provider: OAuth PKCE, OpenAI-compatible chat/SSE, catalog discovery (drops unusable models), vision and reasoning from the catalog, quota meters, and daily/new-user credit check-in. Single-account E2E and two-account failover/session affinity are done; quota-exhaustion failover remains pending.

### 中文

- 1. Codex 出站伪装 User-Agent 升至官方稳定版 `0.166.0`（`rust-v0.166.0`）；CPA pin 仍为 0.154。
- 2. 登录页左侧改为实时进行中演示（节奏慢于 Overview），不再是静态标题；访问页聊天空状态、助手供应商标与复制控件与控制台其他位置一致。
- 3. 新增实验性华为云码道 CodeArts 供应商：OAuth PKCE、OpenAI 兼容对话/SSE、模型目录（剔除不可用模型）、按目录声明的视觉与 reasoning、额度计量，以及每日/新用户积分签到。单账号端到端与双账号失败切换/会话粘性已验收；额度耗尽切换仍待验收。

## 0.7.25 - 2026-10-29

### English

- 1. Overview InflightLiveCard first expand (and re-expand) uses a short body fade instead of staggering every wait pill / slot / fill / outcome — waits for the first live projection (or idle/mock board) so hydrate never fires a handoff storm; later live deltas keep queue→slot / Done·Failed / FLIP motion.
- 2. Mock「示意」demo is off by default when `/api/live` is unavailable (calm idle zeros, no raf). A header switch turns it back on; preference persists in `localStorage`.
- 3. InflightLiveCard drops internal horizontal section rules and most hairline frames; hierarchy uses color wash + spacing instead.

### 中文

- 1. Overview「实时进行中」首次展开（及收起再开）改为短促整体淡入，不再对每个排队 pill / 槽位 / 填充 / 完成失败做 stagger；等首帧 live 投影（或空闲/示意板）就绪后再淡入，避免把 hydrate 当成一串交接飞入；之后的 live 增量仍保留排队→槽位 / 完成·失败 / FLIP。
- 2. 无 `/api/live` 时默认关闭 mock「示意」（空闲零值、无 raf）。卡片标题旁开关可再打开；偏好写入 `localStorage`。
- 3. 「实时进行中」去掉分区横线与多余描边，改靠色块与间距区分层次。

## 0.7.24 - 2026-10-29

### English

- 1. Overview InflightLiveCard selecting (选号) wait rail is visible again: expanded `/api/live` polls at 400ms, 1.6s display dwell (Acquire still immediate), and queue→slot fly-in uses GSAP MotionPath into the bound concurrency cell; cell model/elapsed stays hidden until the fly lands (or a short grace if skipped).
- 2. `/api/live` adds `occupancy` from BoundRequests: each in-flight request maps to its own concurrency cell (model + Bind elapsed). Finishing cells fly to Done/Failed from their own rect (`recent_completions.request_id`), staggered when several finish together — not one shared account animation.
- 3. Worker rail and wait rail use GSAP FLIP for yield/reorder: busy rises with a drag-up feel; remaining wait pills slide up into vacated gaps without fighting the next queue→slot fly.
- 4. Overview Account pool collapses cooling accounts into a summary chip (`N cooling`); details expand on click with a quiet secondary wash. Ready workers stay primary in the list.

### 中文

- 1. Overview「实时进行中」选号/排队重新可见：展开后 `/api/live` 400ms 轮询、选号展示约 1.6s（Acquire 不拖延）；排队→槽位用 GSAP 弧线滑入 Bind 并发格，模型/计秒等飞入落地后再显示（飞不起来则短 grace）。
- 2. `/api/live` 增加 `occupancy`（BoundRequests）：每个在途请求占一个并发格（各格模型与 Bind 秒数）；结束时各格从自身飞向完成/失败（`recent_completions.request_id`），同帧多格会错开——不是整账号共用一个飞出动画。
- 3. Worker 轨与等待轨用 GSAP FLIP 避让上顶：busy 上浮、空闲下沉；选号 pill 飞走后剩余排队上滑补位，不和下一次飞入打架。
- 4. Overview「账号池」将冷却账号收成摘要 chip（「N 冷却」），点击后以安静次级底展开明细；列表优先展示就绪 worker。

## 0.7.23 - 2026-10-29

### English

- 1. Overview InflightLiveCard slot→Done/Failed fly-out now scales down toward the outcome control (shrink in flight) instead of staying near full slot size; after the hairline flash the Done/Failed pill does a short left-right wiggle + scale (stuffed-in feel).
- 2. Overview InflightLiveCard waiting rail keeps a selecting (选号) request visible on `/api/live` `queue` for at least 500ms after Start even after Bind — display-only; Acquire / pickNext are not delayed.
- 3. Overview InflightLiveCard Done/Failed are session counters while the card is expanded (bumped from live completions), not historical totals; rate-limit remaining chips, depth band labels, and cooldown pause styling are removed so the card stays in-progress only. Outcome sinks use a clearer icon chip + label.

### 中文

- 1. Overview「实时进行中」槽位→完成/失败飞出动画改为飞行中缩小落向结局按钮；落地描边闪一下后，完成/失败块再左右轻晃并缩放一点，像被塞进去。
- 2. Overview「实时进行中」等待队列在 Start 后至少保留 500ms 选号投影（即使已 Bind），仅影响 `/api/live` `queue` 展示，不拖延 Acquire / pickNext。
- 3. Overview「实时进行中」完成/失败改为展开会话内计数（随 live 完成事件累加），不是历史总量；去掉顶部限流剩余、深度图限流色带标签与冷却暂停样式，卡片只展示进行中；结局块图标与标签更清晰。

## 0.7.22 - 2026-10-29

### English

- 1. Overview InflightLiveCard waiting rail now shows real selecting (选号) requests from `/api/live` `queue` (Prepare → pool Acquire), reusing existing `request_logs` statuses (`started` / `streaming` / terminal) instead of a parallel inflight API.
- 2. Worker rail order is busy → available → cooldown, and rate-limit remaining time formats with hours when the window is long enough (`Nh Nm`).

### 中文

- 1. Overview「实时进行中」等待队列改为读取 `/api/live` 的 `queue`（Prepare → 选号 → Acquire），复用现有 `request_logs` 状态（`started` / `streaming` / 终态），不另开 `/api/inflight*`。
- 2. 账号槽排序为忙碌 → 空闲 → 冷却，限流剩余时间在足够长时按小时显示（`Nh Nm`）。

## 0.7.21 - 2026-10-29

### English

- 1. Overview adds a collapsible「Live now」card: expand from the concurrency strip to see live account slots (ProviderMark, concurrency cells, real elapsed + shimmer), queue→slot / Done·Failed fly-outs, and amber rate-limit bands from `/api/live` (`workers` / `rate_limits` / `sticky`). Idle live shows zeros; mock demo only when live is unavailable.
- 2. Accounts batch import accepts official WorkBuddy client export packs (`exportType: WorkBuddy-accounts`, nested `{account, auth}`); `workbuddy.cn` maps to the CN region like `codebuddy.cn`.
- 3. Logs and Usage can filter by API key: request logs record which named console key issued each call, and `GET /api/logs/requests|stats|usage` plus `GET /api/usage/cost` accept `api_key=<key id>` (console-key traffic stays unattributed).
- 4. Access chat Flat polish: softer history-rail wash, stage continuous with the page, quieter sidebar selected/hover, softer user bubble and composer — Overview / modal solid-glass untouched.
- 5. Connection-level failures (dial, TLS handshake, reset) no longer cool the account or fail over: the client gets the transport error and the account stays routable (avoids single-account「all accounts are cooling down」loops).
- 6. Qoder and WorkBuddy stream first-byte default is now 60s (`QODER_STREAM_TTFB_MS` / `WORKBUDDY_STREAM_TTFB_MS`, was 30s) so thinking-model cold starts get longer before failover; set either env to keep the old deadline.

### 中文

- 1. Overview 新增可折叠「实时进行中」卡：从并发条展开后，按 `/api/live` 投影展示账号槽（ProviderMark、并发格、真实耗时与流光）、队列→槽位 / 完成·失败飞出，以及琥珀限流色带。空闲 live 显示 0；仅 live 不可用时跑 mock 演示。
- 2. 账号批量导入支持 WorkBuddy 官方客户端导出包（`exportType: WorkBuddy-accounts`、嵌套 `{account, auth}`），并将 `workbuddy.cn` 识别为国内区（与 `codebuddy.cn` 一致）。
- 3. 日志页与用量页支持按 API 密钥筛选：请求日志记录具名控制台密钥；`GET /api/logs/requests|stats|usage` 与 `GET /api/usage/cost` 接受 `api_key=<密钥 id>`（控制台密钥流量不计名）。
- 4. Access 聊天 Flat 回拨：历史轨柔和冷洗、舞台与页面连续、侧栏选中/悬停更安静、用户气泡与作曲区软化——Overview / 弹层 solid-glass 不动。
- 5. 连接层失败（拨号、TLS 握手、连接重置）不再给账号记冷却、也不再换号：客户端直接收到链路错误，账号保持可路由（避免单账号「所有账号都在冷却」死循环）。
- 6. Qoder / WorkBuddy 流式首字节默认时限改为 60 秒（`QODER_STREAM_TTFB_MS` / `WORKBUDDY_STREAM_TTFB_MS`，原 30 秒），思考模型冷启动可多等一会再切号；设对应环境变量可恢复旧时限。

## 0.7.20 - 2026-10-28

### English

- Access Chat uses clearer solid-glass contrast and a stronger history-rail separator.
- Raw API shares the Chat account/model pickers and can switch among Chat Completions, Anthropic Messages, and OpenAI Responses.
- Logs merges Latency and TTFT into one Timing column with three rows: first token, total latency, and output tok/s.
- Access assistant replies show the same timing block after a stream finishes (client-side tok/s from completion tokens).

### 中文

- Access 聊天区对比度更清晰（solid-glass），历史侧栏分隔更明显。
- 原始 API 与聊天共用账号/模型选择，并可在 Chat Completions、Anthropic Messages、OpenAI Responses 三种格式间切换。
- 日志页将延迟与首字耗时合并为一列「延迟」，三行展示：首字、总耗时、输出 tok/s。
- Access 助手回复在流式结束后显示同样的延迟块（客户端用 completion tokens 估算 tok/s）。

## 0.7.19 - 2026-10-28

### English

- Access page uses top-level Chat | Raw API tabs (no raw-API drawer).
- Chat feels like a playground: collapsible thinking, light tool blocks, stream segment fade-in, composer model/account bottom-right, and a collapsible in-page history rail.
- Add Account wizard stacks name and advanced fields (label above full-width controls); max concurrency and priority share a compact two-column row.
- Modal and provider tiles use solid-glass card tokens; picker is a 2-column tile grid with single-line truncated labels, and provider icons blend into the tile surface.
- Add Account dialog width is `36rem` with a shared `sm:min-h-[36rem]` so the picker and form steps stay similarly tall (body scrolls inside when content overflows).

### 中文

- Access 页改为顶层「聊天 | 原始 API」标签（去掉原始 API 抽屉）。
- 聊天侧具备 playground 手感：可折叠思考、轻量工具块、流式段落淡入、作曲区右下模型/账号，以及可折叠的页内历史侧栏。
- 添加账号向导改为标签在上、控件通栏堆叠；最大并发与优先级并排两列。
- 弹窗与提供商磁贴沿用 solid-glass 卡片质感；选择步为两列磁贴、单行截断标签，图标融入磁贴底色。
- 添加账号弹窗宽度 `36rem`，并设共用 `sm:min-h-[36rem]`，使选择步与表单步高度接近（内容超出时在弹窗体内滚动）。

## 0.7.18 - 2026-10-28

### English

- Bump Codex outbound cloaking User-Agent to official stable `0.165.0` (`rust-v0.165.0`). CPA pin stays at 0.154; 0.166 alpha held.
- WorkBuddy outbound sanitize now rewrites the DSH file-reference sentence (`paths the user` → `paths that the user`) on system / developer / assistant messages, matching hub v1.9.0 / #684 so the full FILE_REFERENCE_PROMPT block no longer trips 11-128. User and tool messages stay untouched.

### 中文

- Codex 出站伪装 User-Agent 升至官方稳定版 `0.165.0`（`rust-v0.165.0`）。CPA pin 仍为 0.154；暂不跟 0.166 alpha。
- WorkBuddy 出站清洗对齐 hub v1.9.0 / #684：对 system / developer / assistant 中的 DSH 文件引用句补入 `that`（`paths the user` → `paths that the user`），避免整段 FILE_REFERENCE_PROMPT 触发 11-128；user / tool 消息保持原样。

## 0.7.17 - 2026-10-28

### English

- Add Account login step: primary actions sit in the modal footer (no full-width ink bar); method chips match the console FilterToggle (labels only).

### 中文

- 添加账号登录步骤：主操作改到弹窗页脚（去掉通栏墨色条）；登录方式分段与控制台 FilterToggle 一致（仅文字）。

## 0.7.16 - 2026-10-28

### English

- Add Account picker shows a small CaiAI hosted soft link under the provider tiles (homepage, not a fake provider card).
- CaiAI empty-state soft link now opens the homepage (`https://caiaiu.com`) instead of the affiliate register URL.
- Add Account picker dialog is slightly narrower (`max-w-5xl`) while keeping the 3-column tile grid.
- Add Muse (Meta) as an experimental login-source provider (`meta`, alias `muse`): device-code OAuth against auth.meta.com, mint LLM keys at api.meta.ai, Responses chat with encrypted_content shape validation, and optional Meta Model API key paste.
- Console Add Account picker shows a Muse (Meta) tile; model prefixes accept `meta/` (and `muse/` resolves to `meta`).
- Muse (Meta) device-code login and API-key mint now use the account `proxy_url` when set (else global), matching chat/Responses and CPA credential→global priority.

### 中文

- 添加账号选择弹窗在提供商磁贴下方增加小号 CaiAI 托管软链（首页，非假提供商卡片）。
- 空态 CaiAI 软链改为打开首页 `https://caiaiu.com`，去掉注册页 affiliate 参数。
- 添加账号选择弹窗略收窄为 `max-w-5xl`，仍保持三列磁贴布局。
- 新增实验性登录源 Muse (Meta)（`meta`，别名 `muse`）：走 auth.meta.com 设备码授权、在 api.meta.ai 兑换 LLM Key，聊天走 Responses，并对 encrypted_content 做形状校验透传；也可粘贴 Meta Model API Key。
- 控制台「添加账号」出现 Muse (Meta) 磁贴；模型前缀支持 `meta/`（`muse/` 会解析到 `meta`）。
- Muse (Meta) 设备码登录与 API Key 兑换在设置了账号 `proxy_url` 时走账号代理（否则全局），与聊天/Responses 及 CPA credential→global 优先级一致。

## 0.7.15 - 2026-10-27

### English

- Add-account picker uses Magpie-style grouped provider tiles (Subscriptions / Experimental) for real login sources only.
- Empty Accounts (and Access when no accounts) show a skippable CaiAI hosted soft link, not a fake provider card.

### 中文

- 添加账号第一步改为 Magpie 风格的分组磁贴（稳定订阅 / 实验性），仅展示真实登录源。
- 账号列表为空时（Access 无账号时同理）显示可跳过的 CaiAI 托管软链，不做假 provider 卡片。

## 0.7.14 - 2026-10-27

### English

- Keep Trae caller system prompts by default, forward `response_format`, and report `finish_reason=tool_calls` when Solo emits tools with `stop`, so clients such as MiMo Code do not abort mid-loop.
- Overview no longer carries the usage breakdown and credit deduction history panels; it keeps the gateway status, traffic, account pool, resources and ranking cards.
- The credit expiry distribution moved from Overview to Usage, where it sits under the Stats tab and follows the same time window as the tables above it.
- Overview and Usage both default to the "Today" window; Usage also offers Today on its Quota tab, which previously started at the full retained range.

### 中文

- Trae 默认保留调用方系统提示词，转发 `response_format`，并在 Solo 带着工具调用却返回 `stop` 时改报 `finish_reason=tool_calls`，避免 MiMo Code 等客户端中途停掉。
- 概览移除「用量明细」与「积分扣除历史」，只保留网关状态、流量、账号池、资源与排行卡片。
- 「积分到期分布」从概览移到用量页，位于「统计」标签页内，并跟随上方表格的时间窗口。
- 概览与用量页的时间查询都默认「今天」；用量页的「额度」标签页也新增「今天」，此前默认是全部留存范围。

## 0.7.13 - 2026-10-27

### English

- Access page: the Show raw API control sits beside the Native API title (not far right), and uses a secondary button when collapsed so it is easier to find.
- The display catalog now reloads in the background every 10 minutes by default instead of only when a client asks, so a model an upstream adds appears in `/v1/models` without a manual refresh. Set `CLI2API_CATALOG_REFRESH_INTERVAL` (Go duration such as `15m`, or plain minutes) to change the interval; `0` disables the loop.
- The last successful catalog is persisted in SQLite and restored on boot, and a failed catalog refresh now keeps serving the previous model list instead of returning an empty one.
- `GET /v1/models` reports `catalog.synced_at` and `catalog.stale` beside `data`; upstream error text stays on the console endpoint so a scoped API key cannot read another provider's failure.
- `GET /api/model-catalog` (console) returns the catalog sync state with per-provider last success time, last error, and model count; `POST /api/model-catalog` forces a refresh.
- Codex streaming keeps the function name on tool calls: it is read from `response.output_item.added` instead of the argument events, which carry only the item id. Clients no longer receive a tool call whose `name` is empty, and a session that recorded one no longer has every later request rejected with `Invalid 'input[n].name': empty string`.
- Add opt-in earliest-expiry-first (FEFO) account routing. It ranks accounts only inside the same provider family by their nearest spendable credit-package expiry, rotates accounts expiring on the same UTC+8 day, and falls back to round-robin when a provider has no package dates. Existing round-robin, weighted round-robin, fill-first, affinity, pinning, region/provider gates, cooldowns, and failover are unchanged.
- Refresh a FEFO account's quota after each completed response or stream (coalesced per account) and re-probe accounts whose trusted packages all expired, so newly granted or spent credits change the next selection without waiting for a manual refresh.
- Expose WorkBuddy package expiry as FEFO-eligible only for personal identities with a complete, paginated result. Enterprise/shared identities, full result pages, undated packages, and other providers' reset windows or token lifetimes never invent a priority.
- Add the FEFO option to System → Account routing strategy and document that Qoder, Trae, Devin, Command Code, and Codex do not currently provide per-package credit expiry, so their accounts stay in the unknown-date cohort.
- Add the China-region Kimi Code provider: sign in with the official device-code flow (or import the credential the Kimi Code client already stored), discover the subscription's real model list with its context window, thinking efforts, vision and tool support, and serve `/v1/chat/completions`, `/v1/responses` and `/v1/messages` from it.
- Kimi Code accounts show the four subscription usage windows (5-hour, 7-day, monthly, monthly-code) in the console, refresh their access token automatically, and can be routed alongside every other provider in the account pool.
- Kimi Code models accept a console reasoning default on the Providers page; a request that does not specify a level uses it, then the model's own default.
- Kimi Code is import-only: import the credential the client already stored, but export is not offered, because the credential is a bearer token pair and exporting it would hand out the account.

### 中文

- Access 页：「展开原始 API」按钮紧挨「原生 API」标题（不再靠右），收起态使用 secondary 按钮样式，更容易发现。
- 模型目录改为后台自动刷新，默认每 10 分钟一次，不再只在客户端请求时才拉取，上游新增的模型无需手动刷新就会出现在 `/v1/models`。刷新间隔用 `CLI2API_CATALOG_REFRESH_INTERVAL` 调整（Go duration 如 `15m`，或纯数字表示分钟），设为 `0` 关闭定时刷新。
- 最近一次成功的模型目录会写入 SQLite 并在启动时恢复；目录刷新失败时继续使用上一次的有效列表，不再返回空列表。
- `GET /v1/models` 在 `data` 旁边新增 `catalog.synced_at` 与 `catalog.stale`；上游错误文本只留在控制台接口，限定供应商的 API Key 读不到其他供应商的失败原因。
- 控制台 `GET /api/model-catalog` 返回目录同步状态（每个供应商的上次成功时间、失败原因、模型数量），`POST /api/model-catalog` 立即刷新一次。
- Codex 流式工具调用保留函数名：名字改从 `response.output_item.added` 的 item 读取，参数事件本身只带 item id。客户端不会再收到 `name` 为空的工具调用，之前记录过这种调用的会话也不会再被 `Invalid 'input[n].name': empty string` 整轮拒绝。
- 新增可选的同供应商最早到期优先（FEFO）调度：只在同一供应商内按最近可消费积分包到期日排序，同一 UTC+8 自然日到期的账号公平轮询；供应商没有积分包日期时回退轮询。原有轮询、加权轮询、顺序填满、会话粘性、固定账号、地域/供应商限制、冷却与故障切换保持不变。
- 每次响应或流结束后异步刷新该账号额度（按账号合并请求），并重新探测积分包已全部过期的账号，让新增或已消耗的积分立即影响下一次选择，无需手动刷新。
- 仅 WorkBuddy 个人身份且分页结果完整的积分包参与 FEFO 优先级；企业/共享身份、满 100 条的未确认列表、无日期包，以及其他供应商的重置窗口或令牌有效期都不会被伪造成到期优先级。
- 在「系统 → 账号调度策略」增加 FEFO 选项，并说明 Qoder、Trae、Devin、Command Code、Codex 当前不提供逐包积分到期信息，其账号保持未知日期分组。
- 新增中国区 Kimi Code Provider：用官方设备码授权登录（也可导入 Kimi Code 客户端已保存的凭证），自动发现该订阅真实可用的模型，以及每个模型的上下文、Thinking 档位、视觉和工具支持，并通过它提供 `/v1/chat/completions`、`/v1/responses` 和 `/v1/messages`。
- Kimi Code 账号会在控制台显示四个订阅额度窗口（5 小时、7 天、月度、月度 Code），自动刷新访问令牌，并和其他供应商一样进入账号池参与调度。
- Kimi Code 模型可在「供应商」页设置控制台默认思考强度：请求未指定档位时先用它，再用模型自身的默认档位。
- Kimi Code 只支持导入、不支持导出：可以导入客户端已保存的凭证，但控制台不提供导出，因为凭证是一对 bearer token，导出等于把账号交出去。

## 0.7.12 - 2026-10-25

### English

- Accounts batch import opens the file picker on mobile again (Safari no longer ignores the hidden-input click), and the confirm sheet fits small screens.

### 中文

- 账号页批量导入在移动端可再次打开文件选择器（Safari 不再忽略隐藏 input 的 click），确认弹层也适配小屏。

## 0.7.11 - 2026-10-25

### English

- Accounts page: batch-import WorkBuddy hub packs with auto-detect (format / provider / region) and a confirm step to choose WorkBuddy CN or Global; other providers are detected but not imported yet. Reuses the existing import API.

### 中文

- 账号页批量导入：自动识别凭证 format / 供应商 / 区，确认后可选择 WorkBuddy 国内版或国际版导入；其它供应商仅识别、暂不导入。复用现有导入接口。

## 0.7.10 - 2026-10-25

### English

- Access chat polish: collapsed thinking pill with spinner/shimmer, grouped tool calls, compact composer selects (menus open upward), message foot with copy + credits.
- Access chat: catalog credits stay on the model picker; per-turn foot notes show tokens + credits only when the stream reports `usage.credits` / `consumed_credits`.
- Access page: multi-turn chat stage with AffectUI-like composer (attach + compact account/model + round send in one pad); thinking / tool-call cards use surface hierarchy; Raw API and endpoints drop heavy borders. Dev preview via `?demo=1` or Preview sample.
- Usage Cost tab leads with quota and tokens for every model; DeepSeek list-price CNY is optional and collapsed by default.
- Fix WorkBuddy credential import camelCase decode; accept hub `workbuddy-accounts` export packs and import multiple accounts in one paste (partial success with success/fail summary).

### 中文

- 接入页对话抛光：思考默认一行 pill（spinner/shimmer）、工具分组折叠、Composer 控件更紧（菜单上弹）、气泡脚注复制 + credits。
- 接入页对话：选型继续用目录 credits；本轮脚注仅在流式 `usage.credits` / `consumed_credits` 有值时显示 token + 消耗。
- 接入页：多轮对话主舞台，Composer 一体卡（附件 + 紧凑账号/模型 + 圆形发送）；思考/工具卡靠表面层级、少描边；原始 API 与端点卡去硬边框。开发预览：`?demo=1` 或「预览样例」。
- 用量「额度」页以各模型的订阅额度与 token 为主；DeepSeek 官方列表价折算改为可选，默认折叠。
- 修好 WorkBuddy 凭证 camelCase 解码；支持 hub `workbuddy-accounts` 整包粘贴批量导入（尽量导入成功项，汇总成功/失败）。

## 0.7.9 - 2026-10-24

### English

- Request-log retention is configurable via `CLI2API_LOG_RETENTION_DAYS` (default 7) and `CLI2API_LOG_MAX_ROWS` (default 20000); invalid values fall back so pruning cannot be disabled by typo. Based on external contribution [#336](https://github.com/caigee-cmd/cli2api/pull/336) by [@YunMo-yanyu](https://github.com/YunMo-yanyu).
- Extend the existing **Usage** console page with a **Cost** tab: quota consumed across providers, DeepSeek list-price equivalent cost (peak / off-peak), stacked cost-over-time chart, per-model breakdown, and the official price table. Stats tab (requests / latency / tokens / credits by model · account · provider) is unchanged. Adds `deepseek-flash` to the pricing catalog. Credits reuse the `#361` `request_usage_details` fallback so numbers match the Stats tab. Based on external contribution [#336](https://github.com/caigee-cmd/cli2api/pull/336) by [@YunMo-yanyu](https://github.com/YunMo-yanyu).
- WorkBuddy streaming requests now fail over when the first response byte never arrives within `WORKBUDDY_STREAM_TTFB_MS` (aligned with Qoder’s first-byte timeout), without dropping the existing 401 token-refresh path. Based on external contribution [#336](https://github.com/caigee-cmd/cli2api/pull/336) by [@YunMo-yanyu](https://github.com/YunMo-yanyu).

### 中文

- 请求日志保留可通过 `CLI2API_LOG_RETENTION_DAYS`（默认 7 天）与 `CLI2API_LOG_MAX_ROWS`（默认 20000 行）配置；非法值回退默认，避免误配关掉清理。基于外部贡献 [#336](https://github.com/caigee-cmd/cli2api/pull/336)（[@YunMo-yanyu](https://github.com/YunMo-yanyu)）。
- 在现有「用量」页增加 **费用** 选项卡：跨供应商订阅额度、DeepSeek 官方列表价折合费用（高峰/闲时）、费用趋势图、按模型明细与官方价格表。统计选项卡（按模型·账号·供应商的请求/延迟/token/额度）保持不变。价格目录补上 `deepseek-flash`。额度汇总沿用 #361 的 `request_usage_details` 回退，与统计页数字一致。基于外部贡献 [#336](https://github.com/caigee-cmd/cli2api/pull/336)（[@YunMo-yanyu](https://github.com/YunMo-yanyu)）。
- WorkBuddy 流式请求在 `WORKBUDDY_STREAM_TTFB_MS` 内收不到首字节时会切换账号（对齐 Qoder 首字节超时），并保留原有 401 刷新 token 路径。基于外部贡献 [#336](https://github.com/caigee-cmd/cli2api/pull/336)（[@YunMo-yanyu](https://github.com/YunMo-yanyu)）。

## 0.7.8 - 2026-10-24

### English

- Access page: rename nav to Access & try / 接入与调试, and split into Chat (single-turn streaming) and Native API (playground + curl) tabs with shared account, model, and Base URL.
- Providers catalog: keep「自定义」reasoning controls from stretching desktop table columns, and stack label + select on mobile cards.
- Align Qoder Cosy fingerprint with hub v1.7.3: CLI 1.1.75, desktop Cosy-Version 0.4.8, undici User-Agent, business/scene/clientip headers, lowercase `agree` data-policy; machineos on all COSY requests, hostname SSE-only.
- Bump Codex outbound cloaking User-Agent to official stable `0.164.0`.
- Pass through inbound `X-Codex-Turn-Metadata`, `X-Codex-Turn-State`, and `X-Codex-Window-Id` on Codex OAuth (non-SIWC) upstream requests, matching CLIProxyAPI’s narrow EnsureHeader set.

### 中文

- 接入页：侧栏改名为「接入与调试」，拆成「对话」（单轮流式）与「原生 API」（调试台 + curl）两个页签，账号、模型和 Base URL 共用。
- 模型目录：自定义推理强度控件不再撑宽桌面表格列；移动端卡片改为标签在上、选择器独占一行。
- Qoder Cosy 指纹对齐 hub v1.7.3：CLI 1.1.75、桌面签到 Cosy-Version 0.4.8、undici User-Agent、business/scene/clientip 头、data-policy 小写 `agree`；machineos 全 COSY 请求携带，hostname 仅 SSE。
- Codex 出站伪装 User-Agent 升至官方稳定版 `0.164.0`。
- Codex OAuth（非 SIWC）上游透传入站 `X-Codex-Turn-Metadata` / `X-Codex-Turn-State` / `X-Codex-Window-Id`，范围与 CLIProxyAPI EnsureHeader 一致、不扩大。

## 0.7.7 - 2026-10-24

### English

- Model catalogs now expose the image-input capability each provider already reports (`WorkBuddy.supportsImages`, QwenWork `is_vl`, Devin and Codex modalities) as `supports_images` on `/v1/models` and `/api/models`. The field appears only when the provider declares support; a route merged across regions keeps it only when every region declares it; Qoder mirrors the worker catalog's `is_vl` when present.
- The documented image boundary now matches the upstream catalogs: WorkBuddy's DeepSeek V4 / V4.1, GLM, Kimi, and other `supportsImages` models accept images through the gateway, while Trae, Command, and Zhipu do not declare image input.
- Overview and Usage get looser mobile density: stacked label/value pairs, card lists for dense tables on small screens, and stronger horizontal scroll on desktop tables—without heavier borders.
- When a new release is available, the sidebar update entry keeps its accent styling and adds a light GSAP left-right nudge every few seconds (skipped under prefers-reduced-motion).

### 中文

- 模型目录新增 `supports_images`：把各 Provider 已解析到的图片能力（WorkBuddy `supportsImages`、QwenWork `is_vl`、Devin 与 Codex 的模态声明）透出到 `/v1/models` 与 `/api/models`。只有上游明确声明时才出现；多地域合并的路由要求每个地域都声明；Qoder 在 worker 目录返回 `is_vl` 时同步透出。
- 文档里的图片能力边界与上游目录对齐：WorkBuddy 的 DeepSeek V4 / V4.1、GLM、Kimi 等 `supportsImages` 模型可以通过网关识图；Trae、Command、Zhipu 未声明图片输入。
- Overview / Usage 小屏疏密度：标签与数值上下排、密集表格改卡片列表，桌面加强横向滚动；不加粗边框。
- 有新版本时，侧栏左下角更新入口保留 accent，并用很轻的 GSAP 左右晃一下（每隔几秒；减动效时只留颜色/圆点）。

## 0.7.6 - 2026-10-24

### English

- Codex outer / CLI OAuth now proactively refreshes with a 96-hour lead (aligned with CLIProxyAPI `CodexOuterRefreshLead`), while Sign in with ChatGPT (SIWC) keeps the short 5-minute lead—so the nominal 10-day JWT is renewed before early upstream invalidation without changing SIWC behavior.
- Codex model catalog adds `gpt-6.1-sol` (GPT-6.1-Sol) from the upstream client model list, with the same slim fields as other `gpt-*` entries.
- Add QwenWork CN and Global daily check-in: account cards now expose the manual action and the off-by-default automatic switch, with per-account and provider default times shared with the existing scheduler.
- QwenWork check-in tries the desktop client's `daily-check-in` claim API first, then falls back to today's server-granted free credits: CN reads the daily wallet balance, Global reports the gateway gap (claim route 404) instead of a fake success.

### 中文

- Codex outer / CLI OAuth 主动刷新提前量对齐 CLIProxyAPI 的 `CodexOuterRefreshLead`（96 小时），Sign in with ChatGPT（SIWC）仍保持 5 分钟短 lead，以便在名义 10 天 JWT 被上游提前作废前续期，且不改变 SIWC 行为。
- Codex 模型目录新增上游客户端列表中的 `gpt-6.1-sol`（GPT-6.1-Sol），字段结构与其它 `gpt-*` 条目一致。
- 新增 QwenWork 国内版/国际版每日签到：账号卡片提供手动签到和默认关闭的自动签到开关，沿用现有的账号级/供应商级签到时间调度。
- QwenWork 签到先调用桌面客户端的每日签到领取接口，接口未开放时改为核对当日服务端发放的免费积分：国内版读取钱包日额度，国际版明确记录网关未开放的原因，不伪造成功。

## 0.7.5 - 2026-10-23

### English

- Scheduled check-in and WorkBuddy keepalive now rate-limit across accounts: each 30s maintenance tick handles at most 2 due accounts, with ~2s + small FNV jitter between them, so a large AutoCheckin fleet no longer bursts upstream in one tick after the configured time (or after 22:00 for keepalive).

### 中文

- 定时签到与 WorkBuddy Keepalive 现按跨账号限速：每个 30 秒 maintenance tick 最多处理 2 个到期账号，账号之间约 2 秒并加小幅 FNV jitter，避免大量 AutoCheckin 账号在配置时刻（或 Keepalive 的 22:00）后同一 tick 背靠背打上游。

## 0.7.4 - 2026-10-23

### English

- Non-lite Codex requests that include tools now preserve an explicit `parallel_tool_calls: false` from the caller instead of forcing `true` (aligned with CLIProxyAPI). Absent values still default to `true`.
- Codex credentials that enable `use_siwc` now keep both the outer ChatGPT OAuth and SIWC partitions. Requests whose User-Agent identifies an official Codex client (`codex-desktop`, `Codex Desktop`, `codex-rs`, `codex_cli_rs`, `codex-tui`, `codex_exec`) ignore `use_siwc`, use the outer token, and fail closed with 401 when the outer `access_token` is missing; refresh on that path only updates the outer partition.
- Overview now shows a credit-expiry distribution: credits grouped by the calendar day they lapse, one colour per account, plus a soonest-expiry table (numeric columns centred) with the daily burn rate needed to spend each batch before it expires (FEFO). Already-expired packages that still hold remain appear in a dedicated bucket.
- Overview adds a usage breakdown table with token split (prompt / completion / total), prefix-cache hit rate, error count and latency, switchable between account / model / realm dimensions and sortable by total tokens, requests, errors or latency, following the selected window (1h / 24h / 7d / 30d / custom). The 30s / visibility refresh quietly reloads this panel with the traffic chart.
- Overview adds a credit deduction history that sums upstream `usage.credit` per account and per model, with KPI tiles for credits deducted, matched tokens, average credits per 1M tokens, valid samples and cache hit rate; requests without a credit reading are excluded and nothing is back-filled, model rates come from the regional price catalog. Credit SQL shares one nullable expression with the #361 zero-coalesced form.
- Overview time switcher gains a **Today** option (calendar day since local midnight → now), placed before 1h.
- Overview now defaults to the Today window on load (was 24h).
- WorkBuddy payload sanitization now rewrites DeepSeek Harness identity sentences and the DSH Web GUI paragraph (and reduces the `DeepSeek Harness` brand prose) on system / developer / assistant messages, matching upstream 11-128 channel-fingerprint fixes. User and tool messages stay untouched.
- WorkBuddy chat no longer treats every post-401 token refresh failure as `login_required`: only real session-dead / auth refresh failures keep that path; transport and 5xx refresh errors stay `unavailable` with a short pool cooldown and a diagnostic Observe entry.

### 中文

- 非 lite 且带 tools 的 Codex 请求会保留调用方显式传入的 `parallel_tool_calls: false`，不再强制改成 `true`（与 CLIProxyAPI 对齐）；未传时仍默认 `true`。
- 启用 `use_siwc` 的 Codex 凭据会同时保留 outer ChatGPT OAuth 与 SIWC 分区。入站 User-Agent 识别为官方 Codex 客户端（`codex-desktop` / `Codex Desktop` / `codex-rs` / `codex_cli_rs` / `codex-tui` / `codex_exec`）时忽略 `use_siwc`、改用 outer token；缺少 outer `access_token` 则直接 401，且该路径下的刷新只更新 outer。
- 概览新增「积分到期分布」：按自然日聚合各账号即将失效的积分，颜色区分账号；并附最近到期提醒表（数字列居中），给出该日到期积分与到期前需要的日均消耗（FEFO）。过期但仍有余额的包单独成桶。
- 概览新增「用量明细」：按维度展示 token 构成（Prompt / Completion / 合计）、前缀缓存命中率、失败数与延迟，可在账号 / 模型 / 域之间切换，并支持按合计 Token、请求数、失败数、平均延迟排序，跟随上方所选时间窗口（1 小时 / 24 小时 / 7 天 / 30 天 / 自定义）。30 秒 / 切回可见时与流量图一并 quiet 刷新。
- 概览新增「积分扣除历史」：按账号与模型汇总上游 `usage.credit`，顶部 KPI 展示扣除积分、匹配 Token、平均积分 / 1M Token、有效样本与缓存命中率；未观测到积分的请求不计入、不做任何回填，模型倍率取自区域价格目录。积分 SQL 与 #361 收敛为可空 / 补零两种包装。
- 概览页顶部时间切换新增「今天」选项（按本地零点到当前的日历日统计），排在「1小时」之前。
- 概览页默认时间窗口改为「今天」（原为 24 小时）。
- WorkBuddy 出站清洗对齐上游 11-128 渠道指纹修复：对 system / developer / assistant 改写 DeepSeek Harness 自我介绍句与 DSH Web GUI 描述段，并将散文中的 `DeepSeek Harness` 缩为 `DeepSeek`；user / tool 消息保持原样。
- WorkBuddy 聊天在 401 后刷新 token 失败时不再一律标成 `login_required`：仅真实 session-dead / auth 刷新失败保留该路径；运输错误与 5xx 刷新失败保持 `unavailable`，走池短冷却，并用现有 Observe 记下可诊断原因。

## 0.7.3 - 2026-10-23

### English

- Current concurrency now tracks live proxy requests (Acquire/Release on the executor). `/api/live` and the sidebar update within a few seconds; health probes no longer overwrite in-flight counts.

### 中文

- 「当前并发」改为按代理正在处理的请求实时加减；`/api/live` 与侧边栏几秒内跟上，健康探活不再覆盖进行中的并发数。

## 0.7.2 - 2026-10-22

### English

- **New** · Overview stats: request outcome mix (ok / incomplete / error / canceled), cache hit rate, streaming share and canceled requests; the account pool lists cooling accounts with reason, countdown and backoff level, plus the session-affinity hit rate.
- **New** · Overview drill-down: click a model, account, provider or error kind, or drag a range on the traffic chart, to open the matching logs. Time windows add 30d and custom; stats auto-refresh every 30s and can be paused.
- **New** · Usage page with sortable tables by model, account and provider (requests, success rate, p95, tokens, cache, credits). The traffic chart switches between requests, tokens and latency.
- **New** · Live concurrency: an overview strip (in-flight vs. capacity, last 60s), per-account in-flight bars and a sidebar indicator.
- **Console** · Roomier sidebar; denser overview without decorative icons; the Accounts page header is one toolbar (status, provider, search, actions).
- **Console** · Calmer styling: one small-text size, smaller radii and shadows, neutral status boxes; pages show content without skeleton fades or entrance animations.
- **Console** · Edit-account modal is wider; the model picker adds search, select all / clear, and flags saved models that left the catalog.
- **API** · New `GET /api/live` for live concurrency. `/api/logs/stats` accepts `dim=model,account,provider` and `limit`, with p95, token, cache and credit totals; `/api/logs/requests` accepts `provider`. Existing calls behave as before.

### 中文

- **新功能** · 概览统计：请求结果构成（成功 / 未完成 / 失败 / 取消）、缓存命中率、流式占比与取消数；账号池列出冷却账号的原因、倒计时与退避等级，并显示会话亲和命中率。
- **新功能** · 概览下钻：点击模型、账号、供应商或错误类型，或在流量图上拖选时间段，直接打开对应日志。时间窗口新增 30 天与自定义；统计每 30 秒自动刷新，可暂停。
- **新功能** · 新增「用量」页，按模型、账号、供应商展示可排序表格（请求数、成功率、p95、Tokens、缓存、积分）；流量图可切换请求 / Tokens / 延迟。
- **新功能** · 实时并发：概览顶部并发条（当前并发 / 总容量、近 60 秒）、每个账号的并发细条，以及侧边栏并发指示。
- **界面** · 侧边栏更宽松；概览更紧凑，去掉装饰图标；账号页顶部合并为一行工具栏（状态、供应商、搜索、操作）。
- **界面** · 样式更克制：小字统一字号，圆角与阴影收小，状态提示改用中性底色；页面加载后直接显示内容，不再有骨架屏淡入和入场动画。
- **界面** · 编辑账号弹窗加宽；模型选择支持搜索、全选 / 清空，并标出已下线的模型。
- **API** · 新增 `GET /api/live` 实时并发接口；`/api/logs/stats` 支持 `dim=model,account,provider` 与 `limit`，返回 p95、Token、缓存与积分合计；`/api/logs/requests` 支持 `provider` 筛选。原有调用行为不变。

## 0.7.1 - 2026-10-22

### English

- **New** · Qoder: optional per-account traffic guard, off by default (`QODER_TRAFFIC_GUARD=on`; `QODER_TRAFFIC_GUARD_CONCURRENCY`, `QODER_TRAFFIC_GUARD_INTERVAL_MS`).
- **New** · WorkBuddy: `X-Private-Data` is configurable via `WORKBUDDY_PRIVATE_DATA=auto|true|false` (default `auto`).
- **New** · Qoder requests resolve the model name / display name to the account's catalog key; unknown models return `model_not_found`.
- **Fix** · `/v1/messages` accepts in-band `role: "system"` messages; Claude Code 2.1.293+ no longer gets 400. (#328)
- **Fix** · Codex Responses-Lite models (e.g. GPT-5.6) send `reasoning.context: "all_turns"`, fixing upstream 400. (#341)
- **Fix** · WorkBuddy keeps `max` reasoning effort when the catalog advertises it, instead of downgrading to `xhigh`. (#343)
- **Fix** · Qoder streams: unique completion `id` per request, finish on `[DONE]`, release the upstream on early close, and fail over heartbeat-only upstreams (`upstream_empty`). (#339, #342, #345)
- **Fix** · Qoder tool calls: non-streaming keeps the full call; an empty `tool_calls` array is ignored. (#338)
- **Fix** · Qoder keeps earlier assistant `reasoning_content`; model key mappings refresh with each catalog refresh. (#340, #346)
- **Fix** · Legacy Qoder accounts (pre-v0.7.0 CLI login, no PAT) fall back to the worker again; no more "account not found". (#337)
- **Fix** · Qoder check-in shows why nothing was claimable; token renewal no longer clears held tokens. (#327)
- **Fix** · A Qoder worker that crashes right after an automatic restart is now restarted again instead of staying dead.
- **Console** · Cleaner look: fewer nested borders, one type scale with the system UI font, larger sidebar text; API key prefix on its own line. (#347, #350)
- **Console** · Settings split into tabs (General, Routing, Security & data, Updates); the sidebar version entry opens release notes and update actions. (#347)
- **Upstream** · Qoder: one client version (1.1.32) across headers, signature and User-Agent (`QoderWork/…` CN, `Qoder/…` intl); streams add `cosy-machineos` / `cosy-machinehostname`. (#349)
- **Upstream** · WorkBuddy client versions: CLI 2.161.0, desktop 5.8.4 / 5.8.3 (CN), IDE 2.168.2, three-part desktop User-Agent. (#349)
- **Upstream** · WorkBuddy: chat 401 refreshes the token once and retries; TLS verification errors are no longer retried or failed over. (#348)
- **Upstream** · Qoder: 10605 queue errors return 429 + `Retry-After` without cooling the account; HTTP 430 shows "client version too low". (#348)
- **Upstream** · Devin: daily vs. weekly quota told apart; cooldown follows the window reset and lifts early once usage recovers. (#348)

### 中文

- **新功能** · Qoder：新增可选的单账号流量守卫，默认关闭（`QODER_TRAFFIC_GUARD=on`；可调 `QODER_TRAFFIC_GUARD_CONCURRENCY`、`QODER_TRAFFIC_GUARD_INTERVAL_MS`）。
- **新功能** · WorkBuddy：`X-Private-Data` 可通过 `WORKBUDDY_PRIVATE_DATA=auto|true|false` 配置（默认 `auto`）。
- **新功能** · Qoder 按模型目录把模型名/显示名解析为账号网关 key，未知模型返回 `model_not_found`。
- **修复** · `/v1/messages` 支持 `messages` 内的 `role: "system"`，Claude Code 2.1.293+ 不再报 400。（#328）
- **修复** · Codex Responses-Lite 模型（如 GPT-5.6）发送 `reasoning.context: "all_turns"`，修复上游 400。（#341）
- **修复** · WorkBuddy 在目录支持 `max` 时不再把推理档位降级为 `xhigh`。（#343）
- **修复** · Qoder 流式：每请求唯一 completion `id`、收到 `[DONE]` 即结束、提前关闭时释放上游、仅心跳的上游以 `upstream_empty` 切换。（#339、#342、#345）
- **修复** · Qoder 工具调用：非流式保留完整调用；空 `tool_calls` 数组不再视为工具调用。（#338）
- **修复** · Qoder 保留历史 assistant 的 `reasoning_content`；模型 key 映射随目录刷新替换。（#340、#346）
- **修复** · v0.7.0 前 CLI 登录、无 PAT 的老 Qoder 账号重新回退 worker，不再报 "account not found"。（#337）
- **修复** · Qoder 签到无可领活动时显示原因；token 续期缺字段时保留原值。（#327）
- **修复** · Qoder worker 在自动重启后立即再次崩溃时会继续重启，不再一直处于 dead 状态。
- **界面** · 控制台更简洁：去掉嵌套线框、统一字号与系统字体、侧边栏加大；API 密钥前缀单独一行。（#347、#350）
- **界面** · 系统设置分为常规 / 路由调度 / 安全与数据 / 版本更新标签页；侧边栏版本入口可查看更新日志并下载/更新。（#347）
- **上游对齐** · Qoder：请求头、签名、User-Agent 统一客户端版本 1.1.32（国内 `QoderWork/…`、国际 `Qoder/…`）；流式补 `cosy-machineos` / `cosy-machinehostname`。（#349）
- **上游对齐** · WorkBuddy 客户端版本：CLI 2.161.0、桌面 5.8.4 / 5.8.3（国内）、IDE 2.168.2，桌面 UA 改为三段式。（#349）
- **上游对齐** · WorkBuddy：对话 401 先刷新 token 再重试同账号；TLS 证书错误不再重试或换号。（#348）
- **上游对齐** · Qoder：10605 排队返回 429 + `Retry-After`，不冷却账号；HTTP 430 提示“客户端版本过低”。（#348）
- **上游对齐** · Devin：区分日/周额度，按窗口重置时间冷却，额度恢复后提前解除。（#348）

## 0.7.0 - 2026-10-19

### English

- Report prompt-cache token usage for Trae, Qoder, and WorkBuddy, streaming and non-streaming. Thanks [@longlixiao-ong](https://github.com/longlixiao-ong) (#293).
- Streams that end with a `finish_reason` but no `[DONE]` no longer return a 502.
- Qoder PAT accounts now run fully in-process (no per-account Node worker), including token refresh, model catalog, quota, and check-in. (#313)
- Quota headline sums plan + add-on + org packs; reasoning streams again for in-process chat.
- Upgrade: existing Qoder accounts keep the worker path until you re-login them with a PAT.
- New QwenWork provider (`qwenwork/` prefix): browser login, chat on all three APIs with tools, live model list, and quota.
- CN region (千问办公) is not yet verified with a real account; Global is verified.
- Pin a region with `workbuddy-cn/…` or `workbuddy-gl/…` (also Qoder); `-auto/` picks the region automatically.
- Bare `qoder/…`, `workbuddy/…`, and unprefixed models behave as before.
- Accounts marked out of quota are re-checked automatically, with backoff from 5 minutes up to 24 hours.
- When every eligible account is out of quota, requests return `429 insufficient_quota` instead of "no accounts available".
- Point README community discussion at the Telegram group instead of LINUX DO, and add a personal WeChat QR for contact in China.
- Trae browser login now completes on its own, even for slow SMS logins; pasting the callback URL still works as a fallback.
- WorkBuddy strips client fingerprint phrases (e.g. from Claude Code) before sending, avoiding upstream error `11128`.
- Qoder streams with no first byte in 30s now fail over to the next account instead of hanging (`QODER_STREAM_TTFB_MS`).
- Worker aborts a stream only after 300s with no new chunk (`QODER_STREAM_TOTAL_MS`); long active streams are not cut.
- Unresponsive Qoder workers are detected and restarted automatically.

### 中文

- Trae、Qoder、WorkBuddy 流式与非流式均返回 Prompt 缓存 token 用量。感谢 [@longlixiao-ong](https://github.com/longlixiao-ong)（#293）。
- 上游带 `finish_reason` 结束但未发 `[DONE]` 的流不再报 502。
- Qoder PAT 账号改为完全进程内运行（不再每账号起 Node worker），token 刷新、模型目录、额度、签到均在进程内完成。(#313)
- 额度总览合计套餐 + 资源包 + 组织资源包；进程内对话恢复思考流输出。
- 升级提示：老 Qoder 账号需用 PAT 重新登录才会切到进程内模式，否则继续走 worker。
- 新增 QwenWork（千问办公）供应商（`qwenwork/` 前缀）：浏览器登录，三种 API 均可对话并支持工具调用，模型列表与额度实时获取。
- 国内版尚未用真实账号验证；国际版已验证。
- 可用 `workbuddy-cn/…`、`workbuddy-gl/…` 指定区域（Qoder 同理）；`-auto/` 由池自动选区域。
- 裸前缀 `qoder/…`、`workbuddy/…` 及无前缀模型行为不变。
- 额度耗尽的账号会自动复查，间隔从 5 分钟逐步退避到 24 小时。
- 所有可用账号都耗尽额度时，返回 `429 insufficient_quota`，而非「无可用账户」。
- README 的社区讨论入口改为 Telegram 群，不再指向 LINUX DO，并增加国内联系用的个人微信二维码。
- Trae 浏览器登录现在可自动完成，短信登录较慢也不会失败；粘贴回调 URL 仍可兜底。
- WorkBuddy 发送前自动改写客户端特征语句（如 Claude Code 注入的内容），避免上游报 `11128`。
- Qoder 流式请求 30 秒内无首字节会切换到下一个账号，不再挂起（`QODER_STREAM_TTFB_MS`）。
- worker 仅在连续 300 秒无新数据时中止流（`QODER_STREAM_TOTAL_MS`），持续输出的长流不会被截断。
- 无响应的 Qoder worker 会被自动发现并重启。

## 0.6.23 - 2026-10-18

### English

- Codex accounts can Sign in with ChatGPT separately from Codex CLI OAuth, so website logins refresh and chat on the matching endpoints.
- Codex SSE now joins a `data:` field split across lines, so a split `response.completed` still reports usage.
- Codex tool schemas drop `minimum` / `maximum` bounds outside signed 64-bit integers, avoiding upstream HTTP 500s from MCP tools.
- Devin accounts leave quota cooldown early once daily and weekly usage windows show remaining quota again.
- Clear WorkBuddy account and model cooldowns after a successful or already-completed check-in.

### 中文

- Codex 账号可与 CLI OAuth 分开使用 Sign in with ChatGPT，网页登录的凭证会走对应的刷新和聊天端点。
- Codex SSE 会把拆成多行的 `data:` 拼回去，拆开的 `response.completed` 仍能带上用量。
- Codex 工具 schema 会去掉超出有符号 64 位整数的 `minimum` / `maximum`，避免 MCP 工具触发上游 HTTP 500。
- Devin 账号在日/周额度窗口恢复有余量后，会提前结束额度冷却。
- WorkBuddy 签到成功或确认今日已签到后，清除账号级和模型级冷却。

## 0.6.22 - 2026-10-16

### English

- Each account can map a client-facing model name to its own real model, and can limit which catalog models it serves.
- Keep quota-exhausted accounts routable for free models. Qoder prices some catalog models at zero (`limited_time_free` tag or a zero `price_factor`), and requests for them spend no credits, but the routing pool filtered every quota-exceeded account unconditionally — leaving those accounts' free models with no account at all. The pool now records which catalog entries the provider prices at zero alongside the cached model list, and the quota filter exempts a request whose model is on that list. Pricing-unknown models are not assumed free, and the exemption is scoped per model, so exhausted accounts stay out of paid routes.
- Send the catalog's gateway model key on Qoder chat. The model catalog publishes a friendly public ID (`qwen3.8-flash`) alongside a distinct gateway key (`qfmodel`). The worker resolved the public ID through the per-account catalog before sending, but the in-process COSY client filled `model_config.key` with whatever the caller asked for. On an account whose gateway routes only the mapped key, that request was never answered — the gateway held it open and the client waited out its own timeout with no error and no bytes in return. The pool now records the public-ID-to-gateway-key mapping from the catalog, and the chat request carries the mapped key. An account whose catalog reports no distinct key keeps its public spelling.
- Fix Qoder chat rejecting multi-turn tool use with `400 InvalidParameter: messages with role "tool" must be a response to a preceeding message with "tool_calls"`. The upstream gateway only pairs a `role:"tool"` message with the assistant turn ahead of it when that assistant message's `content` is a string; OpenAI clients send `"content": null` for a pure tool-call turn, which left the call unregistered. The in-process client now rewrites a nil content on a tool-call turn to an empty string, which the gateway accepts. Call ids, tool results, and all other content shapes pass through untouched.
- Clear a WorkBuddy account's cooldown immediately after a successful daily check-in so newly restored credits can be routed.

### 中文

- 每个账号可以把自己的真实模型映射成对外名字，也可以限制自己只接选中的目录模型。
- 额度耗尽的账号现在仍可路由到免费模型。Qoder 目录中部分模型单价为零（`limited_time_free` 标签或 `price_factor` 为零），请求不消耗积分，但路由池原先无条件排除所有额度耗尽的账号，导致这些账号的免费模型无账号可用。路由池现在在缓存模型列表的同时记录上游报价为零的模型，额度过滤对命中该名单的请求予以豁免。未报价的模型不视为免费；豁免按请求模型限定，额度耗尽的账号依旧不会出现在付费模型的路由上。
- Qoder 聊天请求现在发送目录里的网关模型键。模型目录同时给出一个易读的公网 ID（`qwen3.8-flash`）和一个不同的网关键（`qfmodel`）。Worker 发送前会用账号目录把公网 ID 解析一遍，但进程内 COSY 客户端此前直接把调用方传入的名字填进 `model_config.key`。在只按映射键路由的账号上，这个请求不会得到任何响应——网关把它挂着，客户端一直等到自己的超时，既没有错误也没有数据。路由池现在记录目录给出的「公网 ID → 网关键」映射，聊天请求携带映射后的键。目录未给出不同键的账号保持公网 ID 原样。
- 修复 Qoder 多轮工具调用被上游以 `400 InvalidParameter: messages with role "tool" must be a response to a preceeding message with "tool_calls"` 拒绝的问题。上游网关只在前一条 assistant 消息的 `content` 为字符串时，才把它携带的 `tool_calls` 登记为可配对；OpenAI 客户端对纯工具调用轮次发送的正是 `"content": null`，导致调用未登记、后续 `role:"tool"` 消息被拒。进程内直连客户端现在会把工具调用轮次的 null content 改写为空字符串（网关接受该形状）；工具调用 id、工具结果与其他内容形状均原样保留。
- WorkBuddy 每日签到成功后立即清除对应账号的冷却，让恢复的积分可以马上参与调度。

## 0.6.21 - 2026-10-13

### English

- Browser login no longer opens the authorization page by itself. The URL is shown first, with buttons to open or copy it.
- Top-align the account card check-in row so the status and the scheduled time stay on the same line when the row wraps.
- Honor Devin rate-limit reset times from the response body, and cool an exhausted usage quota for the whole account instead of until local midnight.

### 中文

- 浏览器登录不再自动打开授权页。地址先展示出来，可再选择打开或复制。
- 账号卡片的签到行改为顶部对齐，换行时状态和计划时间不再错位。
- 采用 Devin 响应正文里的限流重置时间，并把用尽的用量配额冷却到整个账号，而不是冷却到本地午夜。

## 0.6.20 - 2026-10-09

### English

- Fix Qoder chat silently returning an empty, spec-invalid completion when the upstream gateway answers 200 with heartbeat frames only. The in-process client now rejects the empty stream before relaying (so the executor can cool the account down and fail over), salvages streams that were cut before the terminal `finish_reason` with a synthesized `stop` / `tool_calls` terminal chunk, and rejects empty non-stream responses instead of fabricating `stop`. Strict OpenAI-compatible clients no longer fail with `Stream ended without finish_reason`.
- Make Qoder quota refresh failures visible to the account refresh endpoint while keeping account readiness intact, and run quota and model catalog refreshes independently.

### 中文

- 修复 Qoder 上游网关偶发 200 + 仅心跳帧时，网关静默返回"空且不合规"的补全。进程内直连客户端现在会在转发前拒绝空流（执行层可冷却该账号并切换到其他账号重试）；对已输出内容但在终态 `finish_reason` 前被切断的流，合成 `stop` / `tool_calls` 终态帧进行挽救；非流式空响应不再凭空合成 `stop` 而是报错。严格的 OpenAI 兼容客户端（如 pi coding agent）不再出现 `Stream ended without finish_reason`。
- 让 Qoder 额度刷新失败在账号刷新接口中可见，同时保持账号就绪状态不受影响，并让额度与模型目录刷新相互独立执行。

## 0.6.19 - 2026-10-07

### English

- Qoder Global accounts can claim the same daily credit campaign as Qoder CN, including automatic check-in. It stays off until the account turns it on.

### 中文

- Qoder 国际版账号可以领取和国内版相同的每日积分活动，并沿用现有自动签到。账号未开启前不会自动签。

## 0.6.18 - 2026-10-07

### English

- Qoder CN check-in no longer sends a partial machine identity. Without the official runtime-info identity, those headers hid the claimable credit campaign.
- Qoder chat now signs requests in the Go process and calls the gateway directly. Per-account Node workers stay for login, model catalog, and quota, and are no longer on the chat path.

### 中文

- Qoder 国内版签到在没有官方 runtime-info 机器身份时不再发送半套机器头。之前这些头会让可领取的积分活动从列表里消失。
- Qoder 聊天改为在 Go 进程内签名并直连网关。每个账号的 Node worker 仍负责登录、模型目录和配额，不再参与聊天请求。

## 0.6.17 - 2026-10-05

### English

- Move the Overview resources card up beside the account pool, ahead of the traffic rankings.

### 中文

- 概览页的资源占用卡片提前到账号池旁边，排在流量排行之前。

## 0.6.16 - 2026-10-04

### English

- Add a Zhipu GLM account. Paste an API key to proxy the official OpenAI-compatible endpoint, with Coding Plan quota on coding keys.

### 中文

- 新增智谱 GLM 账号。粘贴 API Key 即可反向代理官方 OpenAI 兼容端点，Coding Plan 密钥会显示套餐额度。

## 0.6.15 - 2026-10-02

### English

- Run the Qoder CN check-in fingerprint from an executable directory when the account runtime directory cannot run programs.

### 中文

- 账号运行目录不能执行程序时，Qoder 国内版签到会改到可执行目录读取机器指纹。

## 0.6.14 - 2026-10-02

### English

- Fixed the Add Account dialog: the account-type tiles now vertically center the provider icon, radio dot, label, and info button on one line (previously they sat ~8px low), and the dialog title and subtitle are centered.
- Replaced the Codex account mark with the official OpenAI Codex logo (the cloud/`>_` prompt glyph) instead of the generic OpenAI blossom.
- The overview page now shows a Resources card with live memory (RSS) and CPU usage for the server process and each managed worker, refreshed every 5 seconds, plus a new `GET /api/system/resources` endpoint.
- Bounded several unbounded memory paths: non-stream worker responses are capped at 64 MiB, inbound `/v1` request bodies at 64 MiB and console bodies at 1 MiB, per-worker log line buffering at 256 KiB, and the stats cache now evicts entries. Worker SSE parsing no longer retains every frame and builds large strings incrementally instead of repeated concatenation.
- Qoder CN daily check-in now also sends the desktop machine OS, hostname, and risk fingerprint (`Cosy-MachineType` / `Cosy-MachineCode`) that the campaign service requires. v0.6.13 already sent the machine id headers.
- Fix the Overview traffic chart so the success and failure lines each plot their own counts instead of both tracking total requests, and make the failure line cover every non-success outcome (error, incomplete, canceled) so no traffic disappears from the curve.

### 中文

- 修复「添加账号」弹窗对齐：账号类型卡片内的提供方图标、单选圆点、文字和提示按钮现在垂直居中对齐（此前整体偏下约 8px），弹窗标题与副标题改为居中。
- Codex 账号图标换成官方 OpenAI Codex logo（云朵/`>_` 提示符），不再用通用的 OpenAI 花朵标。
- 概览页新增「资源占用」卡片，每 5 秒刷新展示主进程和各 worker 进程的内存（RSS）与 CPU 占用，并新增 `GET /api/system/resources` 接口。
- 收紧了多处内存上限：非流式 worker 响应限制 64 MiB，`/v1` 入站请求体限制 64 MiB、console 请求体限制 1 MiB，单条 worker 日志行缓冲限制 256 KiB，统计缓存加入淘汰；worker SSE 解析不再保留全部帧，大字符串改为增量拼接。
- Qoder 国内版每日签到在 v0.6.13 已发送的机器身份请求头之外，补上活动服务要求的桌面端机器系统、主机名和风控指纹（`Cosy-MachineType` / `Cosy-MachineCode`）。
- 修复概览页流量折线图：成功与失败各自显示自己的计数，不再都跟着总请求数；失败折线覆盖全部未成功请求（失败、未完成、取消），曲线不再丢数据。

## 0.6.13 - 2026-09-29

### English

- Add a system setting to let disabled accounts continue their opted-in automatic daily check-in without making them eligible for chat routing.
- Fix Qoder CN daily check-in by sending the desktop machine fingerprint headers required by the campaign service.
- A routing region latch no longer survives a large change in pool composition. Adding or migrating many accounts of another region now re-seats the route on the largest region instead of leaving the new accounts idle.

### 中文

- 新增系统设置，允许停用账号继续执行已开启的自动签到，同时不会让它们重新参与聊天调度。
- 修复 Qoder 国内版每日签到，补齐活动服务要求的桌面端机器指纹请求头。
- 路由的区域锁定不再跨越大规模的账号池变化。新增或迁移大量其他区域的账号后，路由会重新落到账号最多的区域，而不会让新账号闲置。

## 0.6.12 - 2026-09-29

### English

- The add-account type cards now show only the icon and title. Login details appear when you hover the info button.
- Codex account cards now read the current usage response, so the 5-hour and weekly windows show up instead of staying on "Getting quota…". The subscription tier from that response is shown above the windows.
- A stream that already finished is logged as success when the client disconnects afterward. A disconnect before the stream finishes is still canceled.

### 中文

- 添加账号的类型卡片现在只显示图标和标题。登录方式等说明放到信息按钮上，悬停后再展开。
- Codex 账号卡片现在按当前额度响应读取窗口，5 小时和每周额度会显示出来，不再一直停在「额度获取中…」。响应里的订阅等级会显示在额度窗口上方。
- 流已经结束后客户端再断开，请求日志记为成功。流还没结束就断开，仍然记为取消。

## 0.6.10 - 2026-09-26

### English

- Codex free accounts no longer stay on login failed after a successful sign-in. The console now reads the ChatGPT account id from the login token, and an account that already signed in recovers on the next refresh.

### 中文

- Codex 免费账号登录成功后不再一直显示登录失败。控制台会从登录令牌里读出 ChatGPT 账号 ID，已经登录过的账号会在下次刷新时自动恢复。

## 0.6.9 - 2026-09-25

### English

- Choose an account type from cards instead of a dropdown, with a Codex mark and a scrollable list that keeps the dialog width stable.

### 中文

- 新建账号改为卡片选择渠道，补上 Codex 图标；渠道过多时列表在固定高度内滚动，弹窗保持加宽后的宽度。

## 0.6.8 - 2026-09-25

### English

- Show Codex 5-hour and weekly quota from the account usage probe, and keep a signed-in account on “getting quota” until a real window arrives.

### 中文

- Codex 账号改为从额度探测读取 5 小时和每周窗口；已登录但还没有窗口时显示「额度获取中」，不再显示「额度不可用」或 0/0。

## 0.6.7 - 2026-09-25

### English

- Preserve OpenAI Responses items through Codex native forwarding, while applying the ChatGPT Codex request constraints used by CLIProxyAPI. Chat Completions and Messages requests translated to Codex use the same constraints.
- Add `codex` provider: OpenAI Codex accounts backed by a ChatGPT subscription, with browser OAuth login, automatic token refresh, streaming chat, model catalog, and rate-limit window display.
- Add an experimental **Command Code** (`commandcode.ai`) provider that speaks the CLI's own `/alpha/generate` protocol. That endpoint is not plan-gated, so **every plan works — including the $1 Go plan**, whose Pro-gated `/provider/v1/*` generation endpoints return `403 upgrade_required`. The adapter serves the whole model catalog. Auth is a single `user_…` key, pasted through the existing PAT tab; the model list is read from the anonymous `/provider/v1/models`, and usage is shown from `/alpha/billing/credits` (monthly plan window plus the rolling 5-hour and weekly windows). Streaming is rewritten from the upstream newline-delimited JSON into OpenAI SSE. Experimental: `/alpha/generate` is unpublished and version-coupled, so the pinned CLI version fails loudly rather than degrading silently, and the provider is not production-ready.
- Present Qoder's context window like Trae's Max-context switch. Qoder reports a default window and a larger selectable window per model but has no upstream toggle, so the console now shows the same "default → larger + switch" control it uses for Trae instead of a raw number input. Turning it on sends the model's largest window as the request's `context_length`; turning it off clears the override so requests fall back to the model's default. The window values come from Qoder's own catalog (`default_context_window` / `available_context_windows`) rather than a hardcoded 180000, so glm-5.3-flash shows 1M instead of being capped at 180k. Qoder Global and CN.
- Show Qoder model pricing on the account's model list. Qoder reports a per-model `price_factor` (the multiplier its own client renders as `0.50x Credit`) plus `is_free`/`tags`, but the worker dropped them, so the console showed no price for any Qoder account. The worker now forwards them and the adapter renders the multiplier as the console's credits text. The free badge follows the Qoder client's own rule — the `limited_time_free` tag (or a zero factor) is free, a positive factor is priced — so a model that reports `is_free` alongside a real multiplier (Qwen3.8-Max: `is_free` + `0.5`) shows its multiplier instead of the contradictory "免费 / x0.5" pair. Applies to Qoder Global and Qoder CN.
- Qoder accounts now show their real remaining credits: the account card's headline sums the plan quota, the add-on pack, and the organization resource package instead of reading only the plan quota. Daily check-in rewards are credited to the add-on pack upstream, so before this a plan-only account's card never moved after a check-in (it stayed at e.g. 300 while the reward sat unshown). This matches how the Qoder client itself totals the buckets.

### 中文

- Codex 原生转发保留 OpenAI Responses 的 item，同时按 CLIProxyAPI 的方式改写 ChatGPT Codex 不接受的请求字段。Chat Completions 与 Messages 转成 Codex 请求时使用同一套约束。
- 新增 `codex` provider：基于 ChatGPT 订阅的 OpenAI Codex 账号，支持浏览器 OAuth 登录、自动刷新 token、流式聊天、模型目录和限速窗口展示。
- 新增实验性 **Command Code**（`commandcode.ai`）渠道，走 CLI 自身的 `/alpha/generate` 协议。该端点不受档位限制，**所有套餐均可用 —— 包括 $1 Go 套餐**（其 Pro 专属的 `/provider/v1/*` 生成端点会返回 `403 upgrade_required`）。适配层覆盖整个模型目录。认证只需一把 `user_…` 密钥，经现有 PAT 页签粘贴；模型列表读取匿名的 `/provider/v1/models`；用量从 `/alpha/billing/credits` 展示（月套餐窗口，以及滚动的 5 小时 / 周窗口）。流式响应由上游的换行分隔 JSON 改写为 OpenAI SSE。实验性：`/alpha/generate` 未公开且与 CLI 版本耦合，故钉版不匹配时明确报错而非静默降级，不承诺生产可用。
- Qoder 的上下文窗口改为按 Trae 的「更大上下文」开关呈现。Qoder 每个模型都会上报默认窗口和一个可选更大窗口，但上游没有开关字段，因此控制台不再用裸数字输入框，而是复用 Trae 同款的「默认档 → 更大档 + 开关」。开启时把该模型的最大窗口作为请求的 `context_length` 发出；关闭时清除覆盖值，请求回落到模型默认窗口。窗口数值来自 Qoder 自身目录（`default_context_window` / `available_context_windows`），不再是硬编码的 180000，因此 glm-5.3-flash 显示 1M 而不再被压到 180k。国际版与国内版均适用。
- 账号的模型列表现在会显示 Qoder 模型价格。Qoder 每个模型都带 `price_factor`（其客户端显示为 `0.50x Credit` 的那个倍率）以及 `is_free`/`tags`，但 worker 之前把它们丢掉了，所以控制台对所有 Qoder 账号都不显示价格。现在 worker 透传这些字段，适配层把倍率渲染为控制台的额度文案。免费标记对齐 Qoder 客户端自身的规则——带 `limited_time_free` 标签（或倍率为 0）才算免费，正倍率即视为计费——因此像 Qwen3.8-Max 这种「`is_free` 为真但同时带 0.5 倍率」的模型会显示倍率，而不再出现自相矛盾的「免费 / x0.5」。Qoder 国际版与国内版均适用。
- Qoder 账号现在显示真实剩余额度：账号卡片的主数值改为把「套餐额度 + 加量包 + 组织资源包」三桶相加，而不是只读套餐额度。每日签到奖励在上游是记入加量包的，因此此前仅靠套餐额度的账号在签到后卡片数字始终不动（例如一直停在 300，奖励金额不显示）。这与 Qoder 客户端自身的合计口径一致。

## 0.6.6 - 2026-09-24

### English

- Devin: resolve `chat_model_uid` from the live model catalog instead of hardcoded suffix tables, so renamed or removed thinking variants (e.g. `swe-1-7`, `glm-5-2`) no longer emit stale upstream model IDs. "None" is never chosen as an implicit default effort.
- Devin: pass images embedded in tool results through to the upstream prompt instead of dropping them.
- Stack Devin daily, weekly, and monthly quota meters as separate full-width rows on the account card, instead of sitting side by side.
- Expose WorkBuddy credit-pack expiry in `GET /api/accounts` quota: a new `packages` array carries each pack's remain/used/size plus its `CycleEndTime` (as `end_time` and a Unix `ends_at`), and the top-level `expires_at` / `expiring_remain` report the soonest expiry and how much remaining credit lapses then. The console quota tooltip now shows "N credits expire on D". All fields are `omitempty`; providers that do not report expiry (Trae, Qoder) simply omit them.

### 中文

- Devin：`chat_model_uid` 改为按实时模型目录解析，不再使用硬编码后缀表；上游已改名或移除的思考档变体（如 `swe-1-7`、`glm-5-2`）不会再发出过期模型 ID。默认档不会隐式选择 `none`。
- Devin：工具结果中携带的图片现在会透传给上游，不再被丢弃。
- Devin 日额度、周额度、月额度在账号卡片上各自单独占一行铺满，不再并排挤在一起。
- 在 `GET /api/accounts` 的 quota 中透出 WorkBuddy 积分包到期时间：新增 `packages` 数组按包返回 remain/used/size 以及 `CycleEndTime`（`end_time` 原始串与 Unix 秒 `ends_at`），顶层 `expires_at` / `expiring_remain` 给出最近一次到期时间及该时点将过期的剩余量；控制台配额 tooltip 现在会显示「N 积分将于某日到期」。所有字段均为 `omitempty`，不上报到期信息的 provider（Trae、Qoder）保持缺省。

## 0.6.5 - 2026-09-22

### English

- Console copy buttons now fall back to a hidden-textarea copy when the async Clipboard API is unavailable, so copying works when the console is served over plain http (a non-secure context), not just https/localhost.
- Trae account quota now counts only the General credit bucket; the Work-only bucket (parsed separately) is excluded so it is not summed into the General figure.
- Stretch Devin daily and weekly quota meters across the account card, with the title, used percent, bar, and reset time in one compact stack.
- Add concise acknowledgements for open-source projects that informed the project.
- Preserve cached input token usage in Responses API output for both streaming and non-streaming requests without double-counting total tokens.
- Map upstream `finish_reason: length` results to the Responses API `incomplete` terminal state, including streaming events, request logs, statistics, and UI filters.
- Recover Responses requests from malformed historical function-call arguments by skipping the invalid call/output pair, and avoid emitting invalid JSON arguments in generated Responses output.
- Trae max mode is now only offered on models that declare a real second tier. Models upstream tags for max mode without a larger window or larger ceilings no longer show a toggle that changes nothing (affects Doubao-Seed-2.1-Turbo, kimi-k2.6, kimi-k2.7-code).
- Turning Trae max mode off now restores the default-tier prompt/output ceilings immediately. The toggle only switches the context window server-side; the console derives the shown ceilings from the Max tier at render time, so the previously stuck Max values (e.g. 936k prompt / 64k output) no longer linger until a full catalog refresh.
- Trae login now uses the IDE (PKCE) authorization-code flow: the login URL carries a S256 `code_challenge`, and the pasted callback's `authCodeInfo` code is exchanged at `/trae/api/v3/oauth/ExchangeToken` with the matching verifier and a device public key (EC P-256). Accounts created before the switch keep refreshing with the OAuth client that minted their token (`refresh_client_id`).
- The Trae model catalog now also fetches a second scene (`chat_v3`) and merges it into the primary scene, so models the primary catalog hides as invisible become selectable. Duplicates prefer the entry carrying a credit rate.
- Trae chats are now routed to the catalog scene that actually serves each model. The whole catalog is served through `chat_v3` (which also carries the Max-mode tiers), and only models that scene does not list fall back to `solo_work_lite`. Previously every chat went through `solo_work_lite`, so the six models that scene does not carry (Doubao-Seed-Code, deepseek-v4.1-flash, glm-5.3-flash, glm-5.3-flashx, kimi-k2.8-preview, qwen3.8-flash) failed with a param error, and Max mode was sent to a scene without Max tiers. This is derived from catalog membership, so new models route correctly on the next refresh without changes.
- Preserve WorkBuddy cache-read and cache-write token usage when converting aggregated streaming responses into non-streaming results.
- Retry WorkBuddy daily check-ins when the upstream temporarily reports that a request is still being processed.

### 中文

- 控制台复制按钮在异步剪贴板 API 不可用时回退到隐藏文本框 + execCommand，因此在纯 http（非安全上下文）下打开控制台时复制也能生效，不再只支持 https/localhost。
- Trae 账号额度只统计「通用积分」桶；「Work 专属积分」桶（单独解析）不计入，避免混入通用额度。
- Devin 日额度和周额度条铺满账号卡片，标题、已用百分比、进度条和重置时间落在同一组紧凑块里。
- 在 README 增加简短的开源项目致谢。
- 在 Responses API 的流式与非流式输出中保留缓存输入 Token 用量，同时避免在总 Token 数中重复计数。
- 将上游 `finish_reason: length` 结果映射为 Responses API 的 `incomplete` 终止状态，并同步支持流式事件、请求日志、统计与界面筛选。
- 当 Responses 历史记录包含格式错误的函数调用参数时，跳过对应的调用与输出以恢复请求，并避免在生成的 Responses 输出中发送无效 JSON 参数。
- Trae 的「更大上下文」开关现在只在**确有第二档**的模型上出现。上游标了 max mode 但没有更大窗口、也没有更大上限的模型，不再显示一个点了没反应的开关（涉及 Doubao-Seed-2.1-Turbo、kimi-k2.6、kimi-k2.7-code）。
- 关掉 Trae max mode 后，输入/输出上限**立即**回到默认档。开关在服务端只切上下文窗口；控制台展示层在渲染时从 Max 档取值，因此之前会残留的最大值（如 936k 输入 / 64k 输出）不再需要整表刷新才恢复。
- Trae 登录改用 IDE（PKCE）授权码流程：登录链接带 S256 `code_challenge`，粘贴回调里的 `authCodeInfo` code 连同 verifier 与设备公钥（EC P-256）交到 `/trae/api/v3/oauth/ExchangeToken` 换取令牌。切换前创建的账号继续用签发其 refresh token 的 OAuth client 刷新（`refresh_client_id`）。
- Trae 模型目录额外拉取 `chat_v3` 场景并与主场景合并，使主目录里被标为 invisible 的模型变为可选；重复项优先保留带倍率的条目。
- Trae 聊天现在按「实际提供该模型的目录场景」路由。整个目录默认走 `chat_v3`（该场景也是唯一带 Max 档的），仅当 `chat_v3` 不收录某模型时才回退到 `solo_work_lite`。此前所有聊天一律走 `solo_work_lite`，导致该场景没有的 6 个模型（Doubao-Seed-Code、deepseek-v4.1-flash、glm-5.3-flash、glm-5.3-flashx、kimi-k2.8-preview、qwen3.8-flash）报参数错误，且 Max 模式被发到了没有 Max 档的场景。该路由由目录收录关系推导，新模型下次刷新即自动归位，无需改码。
- 将 WorkBuddy 聚合流式响应转换为非流式结果时，保留缓存读取与缓存写入 Token 用量。
- 当 WorkBuddy 上游暂时返回“请求处理中”时，自动重试每日签到。

## 0.6.4 - 2026-09-19

### English

- Send Qoder CN campaign check-in with the official desktop `Cosy-ClientType` headers so the daily credit activity is not filtered out as unavailable.

### 中文

- Qoder 国内版活动签到补上官方桌面端 `Cosy-ClientType` 请求头，避免每日积分活动被过滤成未开放。

## 0.6.3 - 2026-09-19

### English

- Show Devin daily and weekly included usage as separate account-card meters, including reset time, instead of collapsing them into one tighter percentage.
- Trae CN check-in now sends the device id in the `aha-<hex>` shape the check-in backend expects, so accounts added through the login flow claim their daily credits instead of always failing with `9074 当前参与用户太多`.

### 中文

- Devin 账号卡片按日额度和周额度分开展示，并带重置时间，不再把两条额度压成一条更紧的百分比。
- Trae CN 签到改为按后端要求的 `aha-<hex>` 格式发送设备 ID，通过登录流程添加的账号现在能正常领取每日积分，不再一直报 `9074 当前参与用户太多`。

## 0.6.2 - 2026-09-19

### English

- Collect upcoming release notes as per-PR files in `changelog/unreleased/` instead of a shared Unreleased section that had to be frozen after each tag.
- Switch Qoder CN check-in to the official campaign claim API (`/sash/api/v1/me/campaigns/{id}/claim`) instead of the retired daily-check-in endpoints.

### 中文

- 即将发布的说明改到 `changelog/unreleased/` 按 PR 分文件记录，不再共用 Unreleased 小节、发完再冻结。
- Qoder 国内版签到改为官方活动领取接口（`/sash/api/v1/me/campaigns/{id}/claim`），不再使用已下线的 daily-check-in。

## 0.6.1 - 2026-09-19

### English

- Unify WorkBuddy and Qoder CN check-ins with provider default times, inheritable account overrides, and one scheduler. Keep check-in controls and history on account cards, without a separate navigation entry. Preserve existing WorkBuddy settings; Qoder CN live acceptance remains pending.
- Move the WorkBuddy drop-system-prompt switch off account cards; keep the control and explanation in create and edit.
- Record requested and resolved reasoning levels on request history; show one value when they match, otherwise `requested → resolved`.
- Align the README header mark with the CLI2API wordmark so the C icon centers on the text cap height instead of dropping below the baseline.

### 中文

- 统一 WorkBuddy 与 Qoder 国内版签到：供应商默认时间、账号动态继承/覆盖、公共调度；签到操作和记录留在账号页，不另设签到中心。保留已有 WorkBuddy 设置，Qoder 国内版真实账号验收仍待完成。
- 从账号卡片上移除 WorkBuddy「丢弃系统提示词」开关，改到新建和编辑里，并保留说明文案。
- 请求历史记录请求传入与实际上游的推理强度；两者一致时只显示一档，不一致时用 `请求 → 实际`。
- 让 README 头部的 C 标记与 CLI2API 标题对齐，图标与文字大写高度居中，不再明显低于基线。

## 0.5.7 - 2026-09-18

### English

- Preserve typed upstream stream errors through the OpenAI, Anthropic, and Responses relays so invalid Devin requests do not falsely cool accounts, while transport interruptions remain retryable
- Report Devin cache reads and writes in OpenAI-compatible usage, with prompt
  totals including all upstream input tokens
- Generate Devin chat and account-status protobuf types from extracted descriptors
  with a manual update command; builds and CI use committed Go bindings without
  downloading releases or regenerating schemas
- Neutralize Codex/Desktop MCP-looking tool names for Devin (`mcp__*`, `list_mcp_*`, and any name containing `mcp`) into reversible `cx_tool_*` aliases, restore the originals on tool calls for local execution, scrub residual MCP text on fallback, and if upstream still returns an MCP configuration `permission_denied` retry by stripping those tools then keeping only core local tools (`exec_command` / `write_stdin` / `view_image` / `request_user_input`) with minimal schemas; log each fallback stage and never drop all tools
- Ignore orphan `tool_choice` when Codex compact / recovery turns send a choice with no remaining tools, instead of failing with `tool_choice requires tools`
- Keep session affinity from pinning a later model onto an empty-catalog account, so a Deepseek compact after a Devin turn routes to WorkBuddy instead of Devin

### 中文

- OpenAI、Anthropic 与 Responses 流式转发会保留上游的类型化错误，避免无效的 Devin 请求被错误地冷却账号，同时传输中断仍可重试
- Devin 的缓存读取与写入会显示在 OpenAI 兼容 usage 中，prompt 总数包含全部上游输入 token
- 新增手动更新命令，提取 descriptor 并生成 Devin 聊天与账号状态 protobuf 类型；构建与 CI 直接使用已提交的 Go 文件，不下载发行包或重新生成 schema
- Devin 会把 Codex/Desktop 带 MCP 语义的工具名（`mcp__*`、`list_mcp_*` 以及名称含 `mcp` 的工具）中性化为可逆的 `cx_tool_*` 别名，并在返回的 tool_calls 中还原原名供本地执行；若上游仍返回 MCP 配置类 `permission_denied`，会先清洗残留 MCP 文案并去掉这些工具再试，再失败则只保留核心本地工具（`exec_command` / `write_stdin` / `view_image` / `request_user_input`，最小 schema），每次 fallback 都会打日志，且不再清空全部 tools
- Codex compact / 恢复轮次如果带了 `tool_choice` 但 tools 已被规范化为空，会忽略这个孤立的 `tool_choice`，不再报 `tool_choice requires tools`
- 会话粘性不会再把后续模型钉到空 catalog 账号上，因此 Devin 之后的 Deepseek compact 会走 WorkBuddy，而不是误打到 Devin

## 0.6.0 - 2026-09-19

### English

- Preserve cancellation and deadline causes in stream read failures without cooling healthy accounts; classify typed upstream stream errors once while retaining the original error chain.
- Keep Trae and WorkBuddy model settings marked as default after refresh when the selected reasoning level matches the catalog default; ignore inactive Max settings in the custom-state indicator.
- Clarify setup, administrator versus client keys, compatibility limits, and managed updates; align documentation and README artwork with the accepted refactor boundaries without claiming pending acceptance is complete.
- Keep console-key rotation synchronized with live HTTP authentication and Qoder worker requests without restarting the API server
- Remove per-request update dependency rewrites and restore thread-safe Qoder starter configuration during proxy/key changes
- Restore Responses function namespaces in JSON and SSE output, and preserve qualified tool identities when replaying calls or selecting a function.
- Preserve Qoder user images and image-bearing tool results, emitting tool-result images after their complete ordered tool batch.
- Bridge Responses custom tools through function calls, restoring custom output/events and replaying tool results. Format rules are descriptive, not grammar-enforced; custom input events are emitted after argument collection.

### 中文

- 流读取失败保留取消与超时原因，不再误冷却健康账号；上游类型化流错误统一分类一次，同时保留原始错误链。
- Trae、WorkBuddy 选择目录默认推理等级后，刷新仍显示默认状态；未生效的 Max 设置不再误标为自定义。
- 精简安装与接入说明，区分管理员和客户端密钥，明确兼容范围与托管更新流程；按已验收重构边界同步文档和 README 配图，不将待验收事项写成已完成。
- 控制台密钥轮换会同步到正在使用的 HTTP 鉴权和 Qoder worker 请求，无需重启 API 服务
- 移除更新接口逐请求重写依赖的竞态，并恢复代理/密钥变更时 Qoder 启动器配置的并发安全
- Responses 的 JSON 和 SSE 输出会还原 function 的命名空间，历史调用回放与指定函数选择也会保留完整工具身份。
- 保留 Qoder 用户消息及工具结果中的图片，并在完整、有序的工具结果批次之后发送工具图片。
- 通过 function 调用桥接 Responses custom 工具，还原 custom 输出与事件并回放工具结果。格式规则仅作为描述传递，不强制执行语法约束；custom 输入事件在参数收集后发送。

## 0.5.6 - 2026-09-17

### English

- Expand Codex/Desktop `type: "namespace"` tool wrappers into plain function tools (nested names qualified as `namespace__name`) for the Responses adapter, Trae, and WorkBuddy, and drop hosted shells such as `type: "mcp"` / `web_search` that upstreams reject
- Replay Responses `reasoning` items onto the following assistant message or function call as `reasoning_content`, so WorkBuddy thinking-mode history survives translation
- Accept content-block arrays in Responses `function_call_output` and lift `input_image` blocks into a following user message

### 中文

- Responses 适配层、Trae 与 WorkBuddy 都会把 Codex/Desktop 的 `type: "namespace"` 工具包装展开成普通 function（嵌套名限定为 `namespace__name`），并丢弃上游会拒绝的 `type: "mcp"` / `web_search` 等 hosted 外壳
- Responses 的 `reasoning` 条目会作为 `reasoning_content` 回放到紧随其后的 assistant 消息或函数调用上，WorkBuddy 思考模式的历史得以保留
- Responses 的 `function_call_output` 支持内容块数组，并把 `input_image` 块提升为随后的 user 消息

## 0.5.5 - 2026-09-16

### English

- Source WorkBuddy model credits and free badges from the official catalog instead of hardcoded prices, and let the Providers page request `/api/models?view=regional` so each provider region keeps its own price while Access/Overview stay on the merged catalog
- When the same model is merged across regions with conflicting credits, omit the price on the merged `/v1` and default `/api/models` rows instead of keeping the first account's rate
- Show consumed points under the Tokens column in request history when a provider reports them; keep writing the value on the request log row, and fall back to the request-detail table for rows that only stored it there
- Temporary Devin diagnostic: when upstream returns an MCP configuration `permission_denied`, append a compact tools type/name summary (`tools_diag`) to the error so request logs can show what Desktop sent versus what was forwarded

### 中文

- WorkBuddy 模型积分与免费标记改为读取官方目录；Providers 页通过 `/api/models?view=regional` 按供应商区域展示各自价格，Access/Overview 仍使用合并目录
- 同一模型跨区域合并且价格冲突时，合并后的 `/v1` 与默认 `/api/models` 条目会省略价格，不再保留首个账户的费率
- 请求历史上游若回报消耗点数，会在 Tokens 列下方以绿色小字展示；继续写入请求日志主表对应字段，并对仅记在详情表的历史行做回退读取
- 临时诊断：Devin 上游返回 MCP 配置类 `permission_denied` 时，会在错误信息追加精简的 tools type/name 摘要（`tools_diag`），便于从请求日志对照 Desktop 入站与实际上游转发内容

## 0.5.4 - 2026-09-16

### English

- Alias Codex/Desktop `mcp__*` tools for Devin upstream and restore the original names on tool calls so the local client can execute MCP, while still treating MCP configuration `permission_denied` as an invalid request instead of auth cooldown
- Expand Codex/Desktop `type: "namespace"` tool wrappers into plain function tools for Devin and drop hosted shells such as `type: "mcp"` / `web_search`, which were enough to trip the upstream provider
- Record each request's consumed points (WorkBuddy `usage.credit`) in a dedicated request-detail table and show them in the console request detail, keeping the query-oriented request log row lean

### 中文

- Devin 会对 Codex/Desktop 的 `mcp__*` 工具做上游别名并在返回的 tool_calls 中还原原名，便于本地客户端执行 MCP；MCP 配置类 `permission_denied` 仍归为无效请求，不再按鉴权失败冷却账号
- Devin 会把 Codex/Desktop 的 `type: "namespace"` 工具包装展开成普通 function，并丢弃 `type: "mcp"` / `web_search` 这类 hosted 外壳；此前仅这些外壳就足以让上游失败
- 每次请求消耗的点数（WorkBuddy `usage.credit`）记入独立的请求详情表，并在控制台请求详情中展示；面向查询的请求日志主表保持精简

## 0.5.3 - 2026-09-15

### English

- Add experimental Devin support (`provider=devin`) with browser OAuth or session-token import, Connect-RPC chat stream/non-stream, and a fail-closed TTL model catalog; not claimed production-ready

### 中文

- 新增实验性 Devin 支持（`provider=devin`）：可用浏览器 OAuth 或导入 session token，支持 Connect-RPC 聊天流式/非流式，以及失败即显式报错的 TTL 模型目录；尚未宣称生产可用

## 0.5.2 - 2026-09-15

### English

- Stop rewriting WorkBuddy `deepseek-v4.1-flash` to the stale `deep-model` upstream ID when the live catalog already exposes the native spelling, so chat no longer silently falls back to other models

### 中文

- WorkBuddy 在线上目录已原生提供 `deepseek-v4.1-flash` 时，不再把它改写成过期的上游 ID `deep-model`，避免聊天静默落到其他模型

## 0.5.1 - 2026-09-15

### English

- Allow named API keys to restrict routing to specific provider regions while keeping legacy family grants compatible, and show the same region-aware scope in the model catalog

### 中文

- 支持将命名 API Key 的路由限制到具体供应商区域，同时兼容旧的供应商族授权，并让模型目录使用相同的区域权限过滤

## 0.5.0 - 2026-09-15

### English

- Accept `tool_reference` blocks inside Anthropic tool results and keep them as text instead of rejecting the whole request
- Route outbound traffic through a global HTTP(S) proxy, with an optional per-account override (`direct` / `none` for explicit direct connections; WorkBuddy and Trae account overrides also accept SOCKS5)
- Expose WorkBuddy `deepseek-v4.1-flash` through the catalog alias so the model routes instead of being rejected
- Normalize display-name model inputs (for example `DeepSeek: DeepSeek V4.1 Flash`) to canonical IDs before routing, and classify client-canceled requests as canceled instead of unavailable
- Align create-account and edit-account form fields, and let WorkBuddy accounts set their own daily check-in time
- Add a system-wide WorkBuddy check-in default that new accounts inherit

### 中文

- 接受 Anthropic 工具结果中的 `tool_reference` 块并保留为文本，不再整条请求报错
- 支持统一 HTTP(S) 出站代理，并可对单个账号设置覆盖（`direct` / `none` 显式直连；WorkBuddy 与 Trae 的账号级代理还支持 SOCKS5）
- WorkBuddy 通过目录别名暴露 `deepseek-v4.1-flash`，模型可以正常路由而不再被拒绝
- 将 display-name 形式的模型输入（如 `DeepSeek: DeepSeek V4.1 Flash`）归一化为规范 ID 后再路由，并把客户端主动取消的请求归类为“已取消”而非“不可用”
- 对齐创建和编辑账号表单，并允许 WorkBuddy 账号单独设置每日签到时间
- 系统设置增加 WorkBuddy 默认签到时间，新建账号会继承该时间

## 0.4.10 - 2026-09-12

### English

- Allow CORS preflight requests on the OpenAI-compatible endpoints without weakening API-key authentication on actual requests
- Repair WorkBuddy tool history after a canceled tool round so the next turn is not rejected as a broken tool sequence
- Send WorkBuddy Deepseek V4.1 Flash thinking as official top-level reasoning fields so streamed thinking comes back
- Show WorkBuddy catalog context budgets (default and optional window) on the model list without inventing a Trae Max switch

### 中文

- OpenAI 兼容接口允许跨域预检请求，但实际请求仍必须通过 API Key 认证
- WorkBuddy 在工具调用中途停止后，下一轮会修好不完整的 tool 记录，避免被当成工具序列损坏拒绝
- WorkBuddy 的 Deepseek V4.1 Flash 改为发送官方顶层思考字段，流式思考内容可以返回
- 模型列表展示 WorkBuddy 目录里的默认和可选上下文窗口，不套用 Trae 的更大上下文开关

## 0.4.8 - 2026-09-11

### English

- Preserve cached model routes when the dynamic model catalog is temporarily unavailable, while refreshing genuine model misses
- Let WorkBuddy accounts choose their automatic daily check-in time during creation, with a 21:00 retry for failed attempts
- Enlarge the account-name input in the create-account wizard
- Open request-history details immediately with a loading skeleton while the full record is fetched

### 中文

- 动态模型目录暂时不可用时保留已有模型路由，真实模型缺失时立即刷新目录
- WorkBuddy 账号创建时可选择每日自动签到时间，失败会在 21:00 重试
- 放大创建账号向导中的账号名称输入框
- 点击请求历史后立即打开详情弹窗，并在完整记录获取期间显示骨架屏

## 0.4.7 - 2026-09-10

### English

- Restore opening request-history details by using the table row action event supported by HeroUI

### 中文

- 改用 HeroUI 支持的表格行操作事件，恢复点击请求历史查看详情

## 0.4.6 - 2026-09-10

### English

- Show missing Qoder account quota as loading or unavailable instead of incorrectly labeling it as requiring login

### 中文

- 将 Qoder 账号缺失的额度信息显示为“额度获取中”或“额度不可用”，避免误显示为需要登录

## 0.4.5 - 2026-09-10

### English

- Open runtime log lines in a larger scrollable HeroUI detail modal, and align request-log details with the same roomy layout

### 中文

- 运行日志行可打开更大的可滚动 HeroUI 详情弹窗，并同步优化请求日志详情的宽度与布局

## 0.4.4 - 2026-09-10

### English

- Keep Qoder accounts routable when their base quota is exhausted but an available add-on or organization resource package still has credits, and show resource-package balance in the console

### 中文

- Qoder 主额度用尽但可用附加包或组织资源包仍有余额时继续参与路由，并在控制台展示资源包余额

## 0.4.3 - 2026-09-10

### English

- Remove the fixed 120-second timeout from WorkBuddy non-streaming chat aggregation and preserve upstream read errors instead of reporting a missing [DONE] marker

### 中文

- 移除 WorkBuddy 非流式聊天聚合的固定 120 秒超时，并保留上游读取错误，避免误报缺少 [DONE] 标记

## 0.4.2 - 2026-09-09

### English

- Return cached provider models immediately while refreshing expired catalogs in the background, and deduplicate concurrent catalog loads

### 中文

- 供应商模型目录优先立即返回缓存，并在缓存过期后后台刷新，同时合并并发目录请求

## 0.4.1 - 2026-09-09

### English

- Normalize empty WorkBuddy message content, preserve tool-call messages, and record non-sensitive message-shape diagnostics for request troubleshooting

### 中文

- 规范化 WorkBuddy 的空消息内容，保留工具调用消息，并记录不含正文的消息结构诊断，方便排查请求问题

## 0.4.0 - 2026-09-09

### English

- Load the overview dashboard from a lightweight summary first, fetch account and model details per page in parallel, and cache request statistics briefly to reduce SQLite work during console startup

### 中文

- 首页先加载轻量概览摘要，账号和模型详情按页面并行请求，并短暂缓存请求统计，减少控制台启动时对 SQLite 的读取压力

## 0.3.7 - 2026-09-09

### English

- Add asynchronous stream diagnostics for cancellation source, upstream status, SSE progress, and incomplete streams
- Classify client and request-context stream cancellations separately from upstream unavailability
- Show stream diagnostics in request details without storing prompt or response content

### 中文

- 异步记录流取消来源、上游状态、SSE 进度和未完成流等诊断信息
- 将客户端断开和请求上下文取消与上游不可用分开归类
- 请求详情展示流诊断，但不保存提示词或响应正文

## 0.3.6 - 2026-09-08

### English

- Avoid refreshing every account during console initialization, preventing credential payload timeouts when the account list is large

### 中文

- 控制台初始化不再刷新全部账号，账号较多时不会因排队读取 credential payload 而超时

## 0.3.5 - 2026-09-08

### English

- Persist account quota snapshots and quota-exhausted state in SQLite so account filters and pagination use stored state without refreshing every account on page load
- Add compact provider filters with account counts and make the Accounts page show 20 accounts per page by default
- Simplify the Access page layout and tighten supported endpoint cards
- Accept completed Qoder SSE streams that omit a final [DONE] marker when a finish reason was already received

### 中文

- 将账号额度快照和「额度已用尽」状态持久化到 SQLite，账号筛选和分页直接使用已存状态，不再在页面加载时逐个刷新
- 账号页新增带数量的供应商筛选，并将默认每页显示改为 20 个账号
- 简化 Access 页面布局，收紧支持端点卡片
- Qoder SSE 已收到结束原因但缺少最终 [DONE] 标记时，仍按正常完成处理

## 0.3.4 - 2026-09-07

### English

- Strip empty WorkBuddy chat-stream deltas so clients do not render a flood of blank thinking chunks

### 中文

- WorkBuddy 的 chat 流式不再带上空的 `content` / `reasoning_content`，避免客户端刷出空白思考

## 0.3.3 - 2026-09-07

### English

- Drop the System page version-history hint; the list already opens one release at a time

### 中文

- 系统页历史版本不再显示「一次只展开一条」的说明，列表本身就是一次只开一个版本

## 0.3.2 - 2026-09-07

### English

- Show a compact version history on the System page: one release open at a time, with notes and restore for the three previous versions
- Use plain update copy on the System page: download the update, tap Update now, then refresh after a short countdown
- Explain Models-page defaults: Trae Max is a larger context window, and reasoning intensity is a fallback when the request omits it
- Skip WorkBuddy check-in for the rest of the local day after a success or already-checked-in result, and treat HTTP 400 “already checked in” as that result instead of a failure

### 中文

- 系统页用折叠列表展示近期版本：一次只展开一条，可看说明，并可恢复到最近三个旧版本
- 系统页更新文案改为普通说法：先下载更新，再点立即更新，完成后倒计时刷新页面
- 模型页补充说明：Trae 的 Max 是更大上下文，推理强度只是请求未指定时的默认档，不会锁死每次调用
- 当天本地日历日已签到成功或确认「已签到」后，不再重复打上游、不再写入签到记录；HTTP 400 的「今天已签到」按已签到处理，不再记成失败

## 0.3.1 - 2026-09-07

### English

- Share one provider, region, and model match across API-key allowlists, sticky sessions, and pool picks, and reuse the same chat preflight for `/v1` and compatibility routes
- Canonicalize mixed-case provider IDs when storing accounts and looking up in-process adapters so a routed WorkBuddy account cannot miss its adapter
- Document provider-prefixed model IDs on the Access page, and keep named API keys limited to those providers for both chat routing and `/v1/models`

### 中文

- API key 白名单、会话粘滞和池调度共用同一套供应商 / 区域 / 模型匹配；`/v1` 与兼容接口共用同一套请求预检
- 账号入库和 in-process adapter 查找都按规范供应商 ID，避免 `WorkBuddy` 这类大小写混写选中后找不到执行器
- API 接入页说明可用模型前缀指定供应商；客户端密钥在对话调度和 `/v1/models` 上都只看到允许的供应商

## 0.3.0 - 2026-09-06

### English

- Keep multi-turn conversations on the same account from the first user message by default, including image-only turns, without requiring `X-CLI2API-Session`
- Cache `GET /api/models` for 5 minutes so the console catalog page does not re-hit WorkBuddy or Trae on every load; `?refresh=1` still fetches live. Overview stays uncached.

### 中文

- 同一段多轮对话默认按首条用户消息（含纯图片）粘到同一个账号，不再需要 `X-CLI2API-Session`
- `GET /api/models` 缓存 5 分钟，控制台模型页不再每次都打 WorkBuddy / Trae 目录；`?refresh=1` 仍即时拉取。Overview 不缓存。

## 0.2.48 - 2026-09-06

### English

- Replace the running host-updater binary in place after a managed update and exit so systemd or LaunchAgent starts the new process
- Roll back a failed host-binary swap with the container, stamp updater version into release assets, let an old updater complete one jump, and offer the three previous stable releases on the System page

### 中文

- 托管更新成功后就地替换正在运行的宿主机更新器二进制并退出，由 systemd / LaunchAgent 拉起新进程
- 宿主机二进制替换失败时连容器一起回滚；Release 附件打上 updater 版本号；旧更新器可完成一次升级；系统页可回滚到最近三个稳定版

## 0.2.47 - 2026-09-06

### English

- Show staged update progress and host-updater errors on the System page, instead of leaving the button stuck on Updating
- Keep the update card visible while checking GitHub, reload after a successful restart, and allow cancelling a hung image download or discarding a prepared image

### 中文

- 系统页展示分阶段更新的真实进度和宿主机更新器错误，避免按钮一直停在「更新中」
- 检查更新时不再拆掉更新卡片；重启成功后自动刷新；下载卡住可取消，已下载镜像可放弃

## 0.2.46 - 2026-09-06

### English

- Recommend Docker Compose as the supported install and managed-update path in the README and deployment guide
- Keep an account on a model route after a later catalog refresh omits an ID it already served, and report pool-wide quota cooldown as `insufficient_quota` instead of a generic rate limit

### 中文

- 在 README 与部署说明中明确推荐 Docker Compose 作为官方安装与托管更新路径
- 账号已成功服务过的模型，在后续目录刷新漏掉该 ID 时仍可继续路由；全池额度冷却改为返回 `insufficient_quota`，而不是笼统的限流错误

## 0.2.45 - 2026-09-05

### English

- Add console-selectable account routing strategies: round-robin, weighted round-robin, and fill-first
- Recover failed account runtimes with exponential backoff, and surface starting, recovering, and auth-failed states on account cards
- Show session-affinity TTL, hits, misses, escapes, and the last miss/escape reason on the System page
- Configure per-account concurrency in the console instead of the global `QODER_MAX_INFLIGHT` environment variable
- Align the README and deployment documentation with current provider capabilities, session affinity, API routes, and per-account concurrency settings

### 中文

- 控制台可选择账号调度策略：轮询、加权轮询、填满优先
- 账号运行时启动失败后按指数退避自动恢复，并在账号卡片上展示启动中、恢复中、登录失败状态
- 在系统页展示会话粘性 TTL、命中、未命中、逃逸，以及最近一次未命中/逃逸原因
- 账号并发改为控制台按账号配置，不再使用全局环境变量 `QODER_MAX_INFLIGHT`
- 同步 README 与部署文档，修正当前 Provider 能力、会话粘性、API 端点和账号级并发配置说明

## 0.2.44 - 2026-09-04

### English

- Document the staged update flow and its restart confirmation boundary for the next patch release

### 中文

- 补充分阶段更新流程及重启确认边界的发布说明

## 0.2.43 - 2026-09-04

### English

- Polish the API access console with connection status, compact endpoint cards, and copy/open actions for supported routes
- Expose the Anthropic Messages and OpenAI Responses routes in the console access catalog and overview metadata
- Split managed updates into image preparation and operator-confirmed restart, with durable progress states and rollback kept on the restart step

### 中文

- 优化 API 接入控制台，增加连接状态、紧凑端点卡片，以及支持端点的复制和打开操作
- 在控制台接入目录和概览元数据中展示 Anthropic Messages 与 OpenAI Responses 端点
- 托管更新拆为镜像准备和人工确认重启两步，过程状态可追踪，重启步骤仍保留回滚

## 0.2.42 - 2026-09-04

### English

- Distinguish hard quota exhaustion from prompt token limits, and cool exhausted accounts until the next local midnight
- Keep explicitly identified conversations on one account with bounded in-memory session affinity, same-provider/region escape, and routing-source request logs
- Add stateless Anthropic Messages and OpenAI Responses adapters for text and function-tool conversations

### 中文

- 区分账号额度耗尽和请求 token 超限，真正额度耗尽的账号冷却到本地次日凌晨
- 增加基于显式会话标识的有界内存会话粘性路由、同提供方同区域逃逸，以及路由来源请求日志
- 新增面向文本与函数工具对话的无状态 Anthropic Messages 与 OpenAI Responses 适配层

## 0.2.41 - 2026-09-03

### English

- Make the account toolbar compact enough to keep common actions visible, with overflow reserved for secondary actions
- Reduce account card density so account lists are easier to scan

### 中文

- 收紧账号工具栏，让常用操作直接展示，只把次要操作放进更多菜单
- 降低账号卡片的信息密度，让账号列表更容易浏览

## 0.2.40 - 2026-09-03

### English

- Interrupt active connections instead of waiting for in-flight requests before managed updates; clients can retry interrupted requests
- Load the Accounts page first, refresh account details in small batches, and default pagination to five accounts
- Add compact WorkBuddy check-in status, check-in history, manual check-in, and scheduled daily check-ins around 09:00 and 21:00 local time

### 中文

- 托管更新前不再等待在途请求结束，而是直接中断现有连接并由客户端重试
- Accounts 页面先加载账号列表，再按小批次刷新账号详情，默认分页调整为每页 5 个账号
- 增加紧凑的 WorkBuddy 签到状态、签到记录、手动签到，以及本地时间约 09:00 和 21:00 的每日自动签到

## 0.2.39 - 2026-09-03

### English

- Prevent system updates and overview loading from reusing expired account-refresh contexts while checking account state

### 中文

- 修复系统更新和 Overview 加载复用已过期账号刷新 context 的问题，避免账号列表查询超时

## 0.2.38 - 2026-09-03

### English

- Keep cached account cards visible while health, quota, and model details refresh asynchronously, with inline skeletons and usable pagination

### 中文

- 账号健康状态、额度和模型详情异步刷新期间保留缓存卡片，并显示局部骨架屏，分页仍可用

## 0.2.37 - 2026-09-03

### English

- Make console updates asynchronous: return immediately with a local job ID and show release checks, request draining, SQLite backup, submission, updater progress, failures, and automatic reload as one continuous status flow
- Restore update progress after a page refresh by exposing the preparation job from the system update endpoint

### 中文

- 控制台更新改为异步执行：立即返回本地任务 ID，并连续展示版本检查、等待请求结束、SQLite 备份、提交、宿主机更新、失败和自动刷新状态
- 系统更新接口返回准备任务状态，页面刷新后可以恢复显示更新进度

## 0.2.36 - 2026-09-03

### English

- Add a configurable per-request retry-account budget, with `QODER_MAX_RETRY_ACCOUNTS` capped at 64
- Parse `Retry-After` and reset hints from duration, date, Unix timestamp, and nested provider error payloads; protect short rate-limit hints with a 30-second floor
- Normalize streaming failures into structured OpenAI-compatible SSE error frames and report incomplete or interrupted upstream streams explicitly
- Improve account card text contrast in dark mode, including cooldown details, IDs, and usage metadata

### 中文

- 增加单次请求的可配置账号重试预算，支持 `QODER_MAX_RETRY_ACCOUNTS`，上限为 64
- 支持从 duration、日期、Unix 时间戳和嵌套 provider 错误中解析 `Retry-After`/重置提示，并为过短的限流提示设置 30 秒保护下限
- 将流式失败统一转换为 OpenAI 兼容的结构化 SSE 错误帧，并明确报告上游流中断或未完成
- 提升深色模式下账号卡片的文字对比度，优化冷却详情、账号标识和使用信息的可读性

## 0.2.35 - 2026-09-03

### English

- Exclude accounts marked not ready from routing so stale workers do not consume failover attempts

### 中文

- 路由时排除明确未就绪的账号，避免失效 Worker 消耗 failover 尝试

## 0.2.34 - 2026-09-02

### English

- Make account failure handling scope-aware: quota, authentication, readiness, and upstream failures cool the whole account, while rate limits remain isolated to the affected model; cooling accounts no longer receive requests
- Recognize nested CodeBuddy quota errors such as code `14018`, apply an account cooldown, and expose model-level cooldowns with precise `Retry-After` messages
- Improve the Accounts console with compact cards, a single primary refresh action, matching skeleton dimensions, and live per-model cooldown indicators

### 中文

- 完善账号错误范围处理：额度、认证、就绪状态和上游故障冷却整个账号；限流仍只隔离受影响的模型；冷却中的账号不再接收请求
- 支持识别 CodeBuddy 的嵌套额度错误（包括 `14018`），触发账号冷却，并通过明确的 `Retry-After` 提示模型级冷却
- 优化账号控制台：卡片更紧凑，只保留一个主要刷新操作，骨架屏尺寸与实际卡片匹配，并实时展示模型级冷却状态

## 0.2.33 - 2026-09-02

### English

- Load the Accounts page from a cached lightweight list first, then refresh account health and credits asynchronously; remove the duplicate worker rewarm button so each card keeps one clear refresh action
- Refresh a single account from its card: the button re-probes that one account's health, credits, and model catalog and shows a skeleton while it runs, instead of reloading the whole page

### 中文

- 账号页先加载轻量缓存列表，再异步刷新账号状态和额度；移除重复的 Worker 重启按钮，让每张卡片只保留一个明确的刷新操作
- 账号卡片支持单个刷新：按钮只重新探测该账号的运行状态、额度和模型目录，期间显示骨架屏，不再整页刷新

## 0.2.31 - 2026-09-01

### English

- Paginate the Accounts page so large pools render one page of cards at a time, with the same per-page control used on Logs and Models

### 中文

- 账号页支持分页：账号较多时按页展示卡片，每页数量选择与日志、模型页一致

## 0.2.30 - 2026-08-31

### English

- Clarify account quota usage on the Accounts page by showing used and remaining credits together

### 中文

- 账号页面同时显示已用和剩余额度，额度使用情况更清晰

## 0.2.29 - 2026-08-31

### English

- Fix uneven load across accounts: rotation used a numeric index into a candidate list that shrinks whenever a retry excludes an account or one enters cooldown, which silently re-seated the rotation and left some accounts nearly idle while others absorbed most traffic. Rotation now resumes from the previously picked account's ID, so it stays even as the candidate set changes
- Enforce the per-account concurrency limit: `max_inflight` was stored and shown in the console but never read, so a single account could absorb every concurrent request during a burst. Saturated accounts are now skipped in favour of ones with spare capacity
- Persist cooldowns to SQLite and restore them on start: cooldowns lived only in memory, so every managed update (they run daily) wiped them and let a just-quarantined account walk straight back into rotation
- Make the account priority field actually schedule traffic: it is now a weight (1–100) driving smooth weighted round-robin. Accounts at the default 50 keep plain round-robin, so existing setups behave exactly as before
- Cool down only the affected model: a rate limit or quota error on one model no longer takes the whole account offline for every other model
- Back off on repeated failures: an account failing repeatedly with the same error now cools down progressively longer instead of retrying at a fixed interval, up to 6 hours, and resets as soon as it succeeds
- Keep a route on one region: when no region is pinned, scheduling reuses the region it last served from instead of letting rotation decide, so a mixed-region pool no longer flips between regions

### 中文

- 修复账号间负载不均的问题：轮转此前用数值索引指向一个会收缩的候选列表（重试排除、账号冷却都会让它变小），这会静默重定位轮转位置，导致部分账号几乎空闲而另一些承担大部分流量。现在轮转从上次选中账号的 ID 继续，候选集变化时分布依然均匀
- 账号并发上限真正生效：`max_inflight` 此前只存储并在控制台展示，从未参与选号，突发流量下单个账号会吞掉全部并发请求。现在达到上限的账号会被跳过，优先调度有余量的账号
- 冷却持久化到 SQLite 并在启动时恢复：冷却此前仅存于内存，每次自动更新（每天执行）都会清空，刚被隔离的账号会立刻回到轮转中
- 账号优先级字段真正参与调度：现在作为权重（1–100）驱动平滑加权轮转。保持默认 50 的账号行为与之前完全一致
- 只冷却受影响的模型：单个模型限流或额度耗尽不再让整个账号对其他模型下线
- 重复失败时逐步退避：同一账号反复出现同类错误时，冷却时间会逐步延长（上限 6 小时），成功后立即归零
- 路由保持在同一个 region：未固定 region 时沿用上次服务的 region，而不是由轮转位置决定，混合 region 的账号池不再来回切换

## 0.2.28 - 2026-08-31

### English

- Fix Trae quota errors (code 4008) never failing over: Solo answers HTTP 200 and reports the quota failure later inside the SSE body, so the executor treated the attempt as successful and returned the error to the client. The rewritten stream now surfaces that terminal error once drained, and the API relays it back into the pool so the account is cooled for 6 hours instead of being retried while exhausted
- Fix WorkBuddy usage-limit cooldown ignoring the reset time the upstream reports: a `6004` message carries an absolute reset timestamp (`将在 2026-09-01 13:56:47 UTC+8 重置`), but the account only cooled for the generic 60-second fallback and immediately burned more quota. The cooldown now waits until that timestamp (interpreted as UTC+8) and falls back to 60 seconds when no reset time is present

### 中文

- 修复 Trae 额度错误（code 4008）从不故障切换的问题：Solo 先返回 HTTP 200，额度失败在 SSE 流体内稍后才到达，执行器因此把这次尝试当成成功并把错误直接抛给客户端。现在重写后的流会在读取完毕后抛出该终止错误，API 层再把它回填进调度池，使账号冷却 6 小时，而不是在额度耗尽期间被反复选中
- 修复 WorkBuddy 用量限流冷却忽略上游重置时间的问题：`6004` 报文中带有绝对重置时刻（`将在 2026-09-01 13:56:47 UTC+8 重置`），但账号此前只按通用 60 秒回退冷却，随即继续消耗额度。现在冷却会等到该时刻（按 UTC+8 解析），报文没有重置时间时才回退到 60 秒

## 0.2.27 - 2026-08-31

### English

- Fix Trae and WorkBuddy per-model settings (max mode, reasoning effort) never taking effect: the console stores them under the canonical model key while chat requests looked them up with a plain lowercase match, so mixed-case Trae model IDs and underscored public IDs missed the saved row; lookups now share one canonical key, cold-catalog refreshes no longer drop max mode, and a requested-but-unsupported max mode is logged instead of silently dropped

### 中文

- 修复 Trae / WorkBuddy 模型设置（max 模式、推理档位）从不生效的问题：控制台按规范化模型 key 存储，而聊天请求只用小写匹配查找，混合大小写的 Trae 模型 ID 和带下划线的公开 ID 会查不到已保存的设置；现在两侧统一使用同一个规范化 key，冷启动目录刷新不再丢掉 max 模式，请求了但模型不支持 max 模式时会记录日志而不是静默丢弃

## 0.2.26 - 2026-08-31

### English

- Rewrite the README opening around Qoder, WorkBuddy, and Trae CN Solo; center the title, badges, and hero; drop the Docker image badge
- Point README community discussion at LINUX DO, drop the CI badge, and keep documentation links on files that remain public
- Stop tracking maintainer design, plan, and provider notes; they stay local through `.gitignore`
- When the cross-provider model pool is disabled, reject bare model IDs instead of silently routing them to Qoder
- Enable the cross-provider model pool by default, persist the setting in SQLite, and move its toggle to System settings; upgrades initialize the missing setting to enabled and no migration is needed; `CROSS_PROVIDER_MODEL_POOL` is no longer used
- Remove the account card hover lift; the card no longer moves under the cursor
- Add-account wizard: the login-done message keeps the neutral surface and marks success with a check icon instead of an all-green box
- Logs page: default to last 1 hour instead of all time, darken the selected filter/chip color, and split search into exact model / account / request-ID dropdowns that load candidates and select before filtering (no more fuzzy free-text search)
- Sidebar status footer: show a skeleton while refreshing so it no longer flashes "degraded 0/0" on reload

### 中文

- README 开头改为列出 Qoder、WorkBuddy、Trae 国内 Solo，标题、徽章和 Hero 居中，并去掉 Docker Image 徽章
- README 增加 LINUX DO 社区入口，去掉 CI badge，文档链接只保留仍公开发布的文件
- 不再跟踪维护用的设计、计划和上游调研文档，改由 `.gitignore` 留在本地
- 关闭跨 Provider 模型池后拒绝 bare model ID，不再静默回落到 Qoder
- 跨 Provider 模型池默认开启，设置持久化到 SQLite，并移入「系统设置」开关；升级时缺失配置会直接写入开启状态，不需要新增迁移；不再使用 `CROSS_PROVIDER_MODEL_POOL` 环境变量
- 账号卡片去掉悬停上浮，悬停不再移动卡片
- 添加账号向导：登录完成提示保持中性底面，用绿色对勾标记成功，不再整盒变绿
- 日志页默认最近 1 小时，加深选中的筛选项颜色，并把模糊搜索拆成必须选后才过滤的模型 / 账号 / 请求 ID 下拉选择，不再支持自由文本搜索
- 侧边栏状态栏：刷新时显示骨架屏，不再闪成「降级 0/0」

## 0.2.24 - 2026-08-30

### English

- Add opt-in WorkBuddy daily check-in and token keepalive, plus console actions to check in now and refresh credits

### 中文

- WorkBuddy 支持账号级每日签到与 token 保活（默认关闭），控制台可立即签到并刷新积分

## 0.2.23 - 2026-08-30

### English

- Keep Signal Cyan on the C tip and scan only; primary buttons, focus, and selection use Charcoal Ink

### 中文

- Signal Cyan 只留在 C 的下唇和扫光；主按钮、聚焦和选中改走墨色

## 0.2.22 - 2026-08-30

### English

- Replace the bolt favicon and console mark with the single-rail C (cyan tip), and use the same path as a scan loader
- Lock the console accent to Signal Cyan so buttons, focus, and the C mark share one color instead of HeroUI blue
- Recolor README diagrams onto the same zinc-and-cyan palette, dropping leftover violet and ivory
- Match the account-card quota skeleton to the meter hairline instead of a capsule

### 中文

- 浏览器图标和控制台 mark 从闪电换成单轨 C（青尖），加载态沿同一条轨扫光
- 控制台强调色锁成 Signal Cyan，按钮、聚焦和 C 标共用一色，不再用 HeroUI 蓝
- README 示意图改走同一套锌灰 + 青，去掉残留的紫和象牙色
- 账号卡额度骨架圆角改成和额度细条一致，不再用胶囊

## 0.2.21 - 2026-08-30

### English

- Restyle the console on HeroUI v3 default tokens and compound primitives, replacing the ivory overlay, custom 32px chrome, and hand-rolled alerts, search, pagination, and empty states
- Lock console selection, radii, and type to one language: accent-soft selected chrome, Outfit + IBM Plex Mono, and ink-plus-cyan brand marks instead of mixed blue / white / violet fills
- Show HeroUI skeletons on first page load and on refresh or filter fetches, instead of a session spinner or leftover dashes
- Replace the hand-drawn Overview traffic SVG with a Recharts area chart on HeroUI tokens, and keep the GSAP line-draw entrance
- Strip leftover marketing chrome: login kickers, always-on status dots, colored left bars, and uppercase micro-labels
- Replace native Logs and Models filter dropdowns with compact HeroUI Select controls that match the 32px toolbar
- Add named client API keys with optional provider allowlists, and show the console administrator key on System
- Store an empty client-key provider allowlist as `[]` instead of JSON `null`
- Keep the v0.2.20 bytes for provider-model settings migration 007, and accept the later tab-indented checksum so existing databases can boot
- Explain on System when the host updater is missing, instead of showing the raw Unix socket error
- Show Trae Max-context and per-model reasoning controls, and WorkBuddy reasoning levels, on Models; persist those defaults and send them on chat

### 中文

- 控制台改走 HeroUI v3 默认 token 和复合原语，去掉象牙色覆盖、自定义 32px 控件，以及手写的提示、搜索、分页和空状态
- 选中态、圆角和字体锁成一套：选中走 accent-soft，界面 Outfit + IBM Plex Mono，品牌 mark 改为墨色闪电加青点，不再混用蓝 / 白 / 紫填充
- 第一次进入页面、刷新和打接口的筛选改走 HeroUI 骨架，不再用登录转圈或留下一排破折号
- 总览流量图改用 Recharts 面积图，颜色走 HeroUI token，入场仍用 GSAP 描线
- 去掉登录页 kicker、常亮状态点、彩色左边条和全大写微标签
- Logs 和模型页的筛选下拉改用紧凑 HeroUI Select，高度对齐 32px 工具栏
- 新增可限制供应商的客户端 API 密钥，并在系统页显示控制台管理员密钥
- 客户端密钥未限制供应商时写入 `[]`，不再存成 JSON `null`
- 007 供应商模型设置迁移保持 v0.2.20 原文，并接受后来误改缩进后的 checksum，已有数据库可以启动
- 系统页在没有宿主机更新器时说明更新条件，不再直接显示 Unix socket 报错
- 模型页为 Trae 显示 Max 上下文和推理强度，为 WorkBuddy 显示推理档位；默认值会保存，并在对话请求里带上

## 0.2.20 - 2026-08-29

### English

- Keep the v0.2.18 bytes for request-log provider migration 006, and accept the v0.2.19 tab-indented checksum so existing databases can boot

### 中文

- 006 请求日志供应商迁移保持 v0.2.18 原文，并接受 v0.2.19 误改缩进后的 checksum，已有数据库可以启动

## 0.2.19 - 2026-08-29

### English

- Make the Overview traffic chart taller so the area/line plot is readable
- Give the Overview traffic chart a full-width row so the series can use the console width
- Close the add-account dialog after a Trae callback succeeds, and give the pasted callback URL a fixed-height field
- Keep the Qoder context integer on Models, add a Trae Max-context switch, and map OpenAI reasoning fields onto each Trae model's allowed levels
- Size the Logs custom date-range field so start/end datetimes fit, and keep the calendar popover at calendar width

### 中文

- 加高概览流量图，面积折线更容易看清
- 概览流量图单独占一行，折线铺满控制台宽度
- Trae 提交回调成功后关闭添加账号弹窗，并把粘贴框改成固定高度的多行输入
- 模型页保留 Qoder 整数上下文；Trae 增加 Max 开关，并把 OpenAI 推理字段映射到该模型允许的档位
- 日志自定义时间范围加宽到能放下起止日期时间，日历弹层保持日历宽度

## 0.2.18 - 2026-08-29

### English

- Keep Trae pasted-callback errors as JSON instead of Cloudflare HTML, and keep Trae quota on the account card after refresh
- Treat Trae Solo `1005` / `4008` as quota, fail stream requests before OpenAI chunks when the first Solo event is an error, and send Trae's native catalog spelling (for example `DeepSeek-V4-Flash`)
- Show provider on Logs, Overview account pool, and account-page totals, and add Overview request share by provider family
- Replace the Overview traffic bars with a GSAP-drawn area/line chart, including success/error fill, axes, and hover readout

### 中文

- Trae 粘贴回调失败保持 JSON，不再被 Cloudflare HTML 盖住；刷新后 Trae 额度仍留在账号卡片上
- Trae Solo `1005` / `4008` 按套餐配额处理；流式若开头就是 Solo 错误则先失败再写 chunk；请求使用目录里的原始模型名（如 `DeepSeek-V4-Flash`）
- Logs、概览账号池和账号页统计显示供应商，概览增加按供应商家族的请求占比
- 概览流量图改为 GSAP 绘制的面积折线，带成功/失败分层、坐标轴和悬停读数

## 0.2.17 - 2026-08-29

### English

- Let Trae browser login finish by pasting the full `127.0.0.1/authorize` callback URL when the console cannot receive the loopback redirect
- Replace typed Logs custom time fields with a HeroUI date-range calendar, and filter the Models catalog by account provider instead of upstream `owned_by`
- Widen the account edit dialog and use HeroUI Form, NumberField, and Alert for name, concurrency, and priority
- After starting a managed update, keep Update now pending with a 10-second countdown, then reload the console

### 中文

- Trae 浏览器登录在控制台收不到本机回调时，可粘贴完整的 `127.0.0.1/authorize` 地址完成登录
- Logs 自定义时间改为 HeroUI 日历范围选择；Models 按账号供应商筛选，不再误用上游 `owned_by`
- 账号编辑弹窗加宽，名称、并发、优先级改用 HeroUI Form、NumberField 和 Alert
- 点击立即更新后按钮保持 loading，显示 10 秒倒计时，然后刷新控制台

## 0.2.16 - 2026-08-28

### English

- Add Trae CN Solo as an in-process account type (`provider=trae`, `region=cn`): browser login, credential import/export, live catalog, and OpenAI-compatible chat over `llm_utils_chat` / `solo_work_lite`, without spawning official `traecli`
- Fetch WorkBuddy Global model catalogs from `/v2/enterprises/personal/models` instead of the console OIDC page, and return catalog failures as 503 JSON so reverse proxies do not replace them with HTML
- After dropping caller system prompts, send WorkBuddy an empty leading system message so Global no longer rejects the request with `11128 first message is not system prompt`
- Show account-type skeletons in the add-account dialog until `/api/providers` returns, instead of flashing the default Qoder Global tile
- Show first-token time on Logs and label token counts as input / output
- Drop auth-type from account cards, keep cards mounted on refresh so quota and runtime meters can animate, and give those meters a very light same-hue gradient

### 中文

- 新增 Trae 国内 Solo 账号类型（`provider=trae`，`region=cn`）：支持浏览器登录、凭证导入导出、动态模型目录，以及走 `llm_utils_chat` / `solo_work_lite` 的 OpenAI 兼容对话，不启动官方 `traecli`
- WorkBuddy 国际版模型目录改打 `/v2/enterprises/personal/models`，不再走会 500 HTML 的 console 页面；目录失败改为 503 JSON，避免反代把错误换成 HTML 整页
- 丢弃调用方系统提示词后，仍给 WorkBuddy 补一条空的 system，避免国际版 `11128 first message is not system prompt`
- 添加账号弹窗等 `/api/providers` 返回后再显示类型，加载中用骨架屏，不再先闪默认 Qoder Global
- Logs 请求历史增加首字时间，Tokens 用小字标出输入 / 输出
- 账号卡片去掉认证方式；刷新时卡片保持挂载，额度和状态柱用 GSAP 过渡，色条加很浅的同色渐变

## 0.2.15 - 2026-08-28

### English

- Paginate runtime logs on Logs the same way as request history, newest first
- Filter the Models catalog by provider and paginate the list
- Fix WorkBuddy Global model catalogs: use the Global host from account region, accept CLI agent names besides exact `cli`, and surface catalog errors instead of an empty list
- Replace Access playground account and model tiles with compact side-by-side dropdowns
- Shorten the add-account dialog into two steps: pick type and name first, then sign in; hide concurrency and priority behind advanced options, and switch the type picker to a dropdown when more than six providers are registered
- Set account name, max concurrency, priority, and WorkBuddy drop-system-prompt before login, and edit name, concurrency, and priority on account cards
- Force-refresh account quotas when the console refresh button is used, bypassing the Qoder 15s quota cache
- Keep the Accounts toolbar visible while refresh is loading and show card skeletons instead of stale quota meters
- Drop the colored left accent on account cards; status stays on the chip and runtime meter

### 中文

- 日志页运行日志支持分页，交互与请求历史一致，最新记录在前
- 模型目录可按供应商筛选，并支持分页
- 修复 WorkBuddy 国际版模型目录：按账号区域打到国际站，识别不止精确 `cli` 的 CLI agent，失败时返回明确错误而不再显示空列表
- Access 调试台的账号和模型选择改为并排下拉框，避免模型过多时撑开页面
- 添加账号改为两步：先选类型和名称，再登录；并发和优先级收进高级选项，供应商超过 6 个时改用下拉
- 添加账号时先设置名称、最大并发、优先级，以及 WorkBuddy 的丢弃系统提示词；卡片上也可改名称、并发和优先级
- 控制台点刷新时强制重新拉取账号额度，绕过 Qoder 15 秒额度缓存
- 账号页刷新时保留顶部操作栏，卡片区域显示骨架屏，不再把旧额度留在画面上
- 去掉账号卡片左侧的彩色状态条，状态只留在 Chip 和运行短柱上

## 0.2.14 - 2026-08-28

### English

- Filter Access playground models to the selected account's live catalog instead of the global union
- Add an available-models button on account cards that opens that account's live catalog
- Show request volume, success rate, latency, tokens, and hourly traffic on Overview, with 1h / 24h / 7d windows from SQLite request history
- Shrink Accounts cards: denser identity row, a compact runtime meter, and a quota fill that animates remaining credits
- Show page skeletons again when the console refresh button is used, instead of leaving stale cards on screen
- Show a list skeleton on Logs while filters, pagination, or refresh are loading, without replacing the filter bar

### 中文

- Access 调试台选了账号后，模型列表改为该账号的实时目录，不再用全局并集
- 账号卡片增加「可用模型」按钮，弹窗查看该账号当前目录
- 概览页展示请求量、成功率、延迟、token 与按小时流量，时间窗口为 1 小时 / 24 小时 / 7 天，数据来自 SQLite 请求历史
- 账号卡片改为更紧凑的身份行：运行状态用短柱状指示，额度用填充条显示剩余量
- 控制台点刷新时重新显示骨架屏，不再把旧卡片留在页面上
- 日志页筛选、翻页或刷新时，下方列表显示骨架屏，筛选栏保持不动

## 0.2.13 - 2026-08-28

### English

- Upgrade the pinned Qoder CLIs from 1.1.27 to 1.1.32 (`@qoder-ai/qodercli` and `@qodercn-ai/qoderclicn`), with all worker compat needles re-verified against both new bundles
- Route chat by each account's live model catalog so a request like `hy3` only hits accounts that actually serve it; unknown models return `model_not_available` without cooling healthy accounts
- Render System page release notes as markdown for the current console language, in a box that grows with the text and scrolls when it overflows
- Paginate request history on Logs and filter by time range, account, model, stream mode, and error kind; runtime logs can also filter by account

### 中文

- 钉的 Qoder CLI 从 1.1.27 升级到 1.1.32（`@qoder-ai/qodercli` 与 `@qodercn-ai/qoderclicn`），worker 全部兼容 needles 已在两个新版 bundle 上重新验证
- 聊天按每个账号的动态模型目录选号，`hy3` 这类请求只会打到真正有该模型的账号；全池都没有时返回 `model_not_available`，不再给健康账号打冷却
- 控制台 System 页版本说明按当前语言渲染 markdown，说明框随文本增高，超出后可向下滚动
- 日志页请求历史支持分页，以及时间范围、账号、模型、流式模式、错误类型筛选；运行日志也可按账号筛选

## 0.2.12 - 2026-08-27

### English

- Add a per-account drop-system-prompt switch (on by default, WorkBuddy accounts): caller system prompts are stripped before provider-native chat so upstream content screening no longer rejects them
- Treat upstream content-screening rejections as request-level errors: they return 400 without failing over to other accounts or putting the account into cooldown
- Managed update now jumps directly to the latest stable release instead of advancing one release at a time; the console System page lists every intermediate version the update passes over

### 中文

- 新增账号级「丢弃系统提示词」开关（默认开启，WorkBuddy 账号）：请求发出前剥离调用方系统提示词，避免被上游内容审核拒绝
- 上游内容审核拒绝改按请求级错误处理：直接返回 400，不再向其他账号无谓切换，也不给账号打冷却
- 管理更新改为直接升级到最新稳定版本，不再逐版本前进；控制台 System 页会列出更新经过的全部中间版本

## 0.2.11 - 2026-08-27

### English

- Add Qoder CN accounts as `provider=qoder` + `region=cn`, using pinned `@qodercn-ai/qoderclicn@1.1.27` and `.qoder-cn`
- Wait for the Qoder worker AuthManager before browser or PAT login, so the first click does not fail while WASM is still starting
- Stop locally rejecting oversized Qoder prompts; let the upstream quota or context limit decide
- Keep Qoder failover inside the same region so Global 429s do not land on CN
- Send CodeBuddy CLI 2.139.0 channel headers on WorkBuddy chat, with CN and Global Origin/host kept separate
- Swap the repository front page to the Chinese README; the English README now lives at `README_EN.md`
- Replace the social card and console screenshot with a single overview card (`docs/assets/overview-card.png`) in both READMEs
- Redesign both READMEs around the console design language: add project-native SVG hero, console window, and architecture visuals, and reorder sections so quick start and client setup lead
- Lead both READMEs with a one-line positioning blurb and a bold feature list, and add a user-facing Roadmap section backed by `docs/PLAN.md`
- Slim the READMEs by moving configuration, endpoints, and managed-update details into `deploy/README.md` and the development/release workflow into `docs/DEVELOPMENT.md`
- Plan Phases M (session-sticky routing), N (WorkBuddy check-in and keepalive), and O (more upstream channels)

### 中文

- 支持添加 Qoder 国内版账号（`provider=qoder`，`region=cn`），使用 pinned `@qodercn-ai/qoderclicn@1.1.27` 和 `.qoder-cn`
- Qoder 浏览器 / PAT 登录会先等 worker AuthManager 就绪，避免第一次点击时 WASM 还在启动就报错
- 取消 Qoder 本地超大 prompt 预检，过大请求改由上游额度 / 上下文限制处理
- Qoder 故障切换限制在同一 region，国际版 429 不会打到国内版
- WorkBuddy 聊天补齐 CodeBuddy CLI 2.139.0 通道头，国内版 / 国际版 Origin 与 host 仍分开
- 仓库首页改为中文 README，英文 README 移至 `README_EN.md`
- 两个 README 顶部的社交卡和控制台截图替换为一张概览卡（`docs/assets/overview-card.png`）
- 按控制台设计语言重做两个 README：新增项目原生 SVG hero、控制台窗口与架构图，并重排章节，让快速开始与接入说明前置
- 两个 README 开篇改为一句话定位 + 加粗功能清单，并新增基于 `docs/PLAN.md` 的 Roadmap 小节
- 精简 README：配置、接口与托管更新细节移入 `deploy/README.md`，开发与发布流程移入 `docs/DEVELOPMENT.md`
- 计划新增 Phase M（会话粘性路由）、N（WorkBuddy 签到与保活）、O（更多上游渠道）

## 0.2.10 - 2026-08-26

### English

- Stop probing WorkBuddy accounts through empty-URL `/health`, so signed-in accounts stay ready on the Accounts page
- Show WorkBuddy remaining credits on account cards from the billing meter API

### 中文

- WorkBuddy 账号不再走空 URL 的 `/health` 探活，已登录账号在 Accounts 页保持就绪
- 账号卡片从计费接口展示 WorkBuddy 剩余积分

## 0.2.9 - 2026-08-26

### English

- Route WorkBuddy accounts through the in-process adapter instead of empty-URL Qoder workers
- Enable `CROSS_PROVIDER_MODEL_POOL` so bare model IDs can schedule across Qoder and WorkBuddy; `qoder/` and `workbuddy/` prefixes still pin one family
- Fail over across WorkBuddy accounts on rate-limit or unavailable errors, and return `X-CLI2API-Provider` from the selected account
- Label WorkBuddy CN/Global on account cards and show provider ownership in Access and Models

### 中文

- WorkBuddy 账号改为走进程内适配器，不再当成空 URL 的 Qoder worker
- 支持 `CROSS_PROVIDER_MODEL_POOL`，同名 bare 模型可在 Qoder 与 WorkBuddy 之间调度；`qoder/`、`workbuddy/` 前缀仍可钉死单一上游
- WorkBuddy 限流或不可用时在同类型账号间故障切换，并用实际选中账号返回 `X-CLI2API-Provider`
- 账号卡片正确显示 WorkBuddy 国内版 / 国际版，Access 与模型页展示所属供应商

## 0.2.8 - 2026-08-25

### English

- Emphasize quota percentage on account cards and show the remaining credits as smaller secondary text

### 中文

- 账号卡片突出显示额度百分比，剩余额度改为更小的次要文字

## 0.2.7 - 2026-08-25

### English

- Show each Qoder account's remaining credits and add-on quota on the account card
- Fetch account quota directly from the Qoder cloud API; quota outages never affect account readiness or scheduling

### 中文

- 账号卡片显示每个 Qoder 账号的剩余额度与附加包用量
- 额度直接来自 Qoder 云端 API；额度接口故障不影响账号就绪状态和调度

## 0.2.6 - 2026-08-25

### English

- Add a Logs console page with request history and live runtime output
- Record chat request metadata, failover attempts, tokens, and latency in SQLite
- Capture Go and per-account daemon stderr in a redacted in-memory ring for the console

### 中文

- 新增「日志」控制台页，包含请求历史和实时运行输出
- 将聊天请求元数据、故障切换尝试、token 与延迟写入 SQLite
- 把 Go 与各账号 daemon 的 stderr 捕获到脱敏后的内存环形缓冲，供控制台查看

## 0.2.5 - 2026-08-25

### English

- Add a provider registry and in-process WorkBuddy adapter so CN/Global accounts can share the same console without a Node worker
- Replace account-wizard dropdowns with stacked option tiles so Qoder Global, WorkBuddy CN, and WorkBuddy Global labels stay fully visible
- Use the official WorkBuddy mark for WorkBuddy accounts and keep the Qoder mark on Qoder accounts
- Replace the console brand with a CLI2API line-icon mark on login, sidebar, empty states, favicon, and share cards
- Flush the login password-visibility control to the field edge instead of a floating boxed chip

### 中文

- 新增账号类型注册表和进程内 WorkBuddy 适配器，国内版 / 国际版账号可共用同一控制台，无需 Node worker
- 创建账号向导改为整行平铺选项，Qoder 国际版、WorkBuddy 国内版、WorkBuddy 国际版标题完整显示
- WorkBuddy 账号使用官网标识，Qoder 账号继续使用 Qoder 标识
- 控制台品牌换成 CLI2API 线形图标，覆盖登录页、侧栏、空状态、favicon 和分享卡
- 登录页显示密码按钮贴合输入框右缘，不再浮成独立小方块

## 0.2.4 - 2026-08-24

### English

- Label Qoder Global accounts instead of a generic cloud account, and show the official Qoder mark
- Refresh console chrome: cream/ink primary actions, with green reserved for success and ready states
- Publish bilingual GitHub release notes from `CHANGELOG.md`

### 中文

- 将账号类型从「云账号」改为「Qoder 国际版」，并显示官方 Qoder 图标
- 刷新控制台视觉：主操作为奶油色 / 墨色，绿色只用于成功和就绪状态
- 发布时从 `CHANGELOG.md` 生成中英双语 Release 说明

## 0.2.0 - 2026-08-23

### English

- Replace the supervisor-based pool with a Go-owned SQLite account registry
- Run one isolated Node daemon and HOME per enabled Qoder account
- Add account CRUD, browser OAuth, PAT, native credential import/export, cooldown and failover
- Move deployment to one container with persistent `qoder-data`
- Redesign the HeroUI console with responsive light and dark themes

### 中文

- 用 Go 管理的 SQLite 账号注册表替换 supervisor 进程池
- 每个启用的 Qoder 账号使用独立的 Node daemon 和 HOME
- 增加账号增删改查、浏览器 OAuth、PAT、原生凭证导入导出，以及冷却和故障切换
- 部署改为单容器，并持久化 `qoder-data`
- 用 HeroUI 重构控制台，支持浅色 / 深色主题
