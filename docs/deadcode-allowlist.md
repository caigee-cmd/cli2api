---
id: cli2api-deadcode-allowlist
title: deadcode expected unreachable prefixes
scope: [build, validate]
status: canonical
read-when: interpreting deadcode output from cmd/server roots
summary: Symbols deadcode reports from production roots that are intentional facades, test-only contract probes, or Spec hooks, not deleted-package debt.
related: [docs/DEVELOPMENT.md, docs/PERF.md, docs/REFACTORING.md]
last-updated: 2026-12-18
---

# deadcode allowlist (semantics)

`deadcode` answers “unreachable from these roots,” not “safe to delete.” After the
2026-12-18 cleanup (retired shadow-engine helpers, transport stream factory,
qauth legacy SSE reader, and provider test shims moved beside their tests), the
only expected entries from `deadcode -test=false ./cmd/...` are the classes
below. Every entry is either injected dynamically, part of a documented test
contract, or a test-only façade exported for cross-package tests.

| Class | Representative symbols | Why it looks dead | Keep? |
|-------|------------------------|-------------------|-------|
| Provider Spec hooks | `internal/adapters/*/hooks.go` `Hooks`, `PrepareBody`, `TransformIDs`, `Identity` | Registered through the adapter spec/registry wiring and interface satisfaction; not a direct call edge from `cmd/server` | Yes |
| API compatibility facade | `internal/api` aliases (`gateway_aliases.go`, `compat_wrappers.go`, `api.New`) and the helpers they wrap: `app.RebuildHTTP`, `app.WaitForWorkerAuthManager`, `app.EntryModelRegions`, `App.FetchDisplayModelsFor(Mode)`, `control.Accounts.Import`, `executor.ApplyModelContextDefaults`, `executor.SessionKeyFor`, `gateway.RelayAnthropicStream`, `gateway.RelayOpenAIStream`, `gateway.RelayResponsesStream`, `gateway.RelayOpenAIStreamWithToolNames`, `gateway.RelayAnthropicStreamWithToolNames`, `gateway.ParseStreamUsageLine`, `core/stream.ParseUsageLine` | Test-only shell; production enters through `app.New`, `console`, and `gateway.Handler` | Yes (test facade) |
| Engine compatibility no-ops | `core/engine.Global`, `ForProvider`, `Select`, `ApplyOutboundJSON` | `CLI2API_ENGINE` is a no-op and production is always ModeV2; kept so old call sites and no-op contract tests compile | Yes |
| Routing parity oracle | `core/route.Select` | Pure reference implementation used by `executor` parity tests; production routes through `executor` | Yes (test oracle) |
| Transform/invent diagnostics | `core/policy.RecentInvent`, `ResetInvent`, `RefreshShadowInvent`, `ApplyJSON`, `HasOperator`; `internal/policy` facade (`ShadowInvent`, `RecentInvent`, `ResetInvent`, transforms) | Ring buffer, trace assertions, and legacy-import facade retained for invent-absence/conformance tests; production logging goes through `core/policy` | Yes |
| Protocol mapping documentation | `translate.anthropicToChatRequestDrops`, `anthropicToOpenAIStreamDrops`, `mapAnthropicStopToOpenAI`, `TranslateResponses`, `ChatRequestFromIR` | Same-package doc tables and cross-protocol oracles asserted by translate tests; live gateway uses the IR/stream converters | Yes |
| Typed-decoder reference oracles | `providers/qoder` `frameFromBody`, `busyFromSSEBody`, `upstreamError`, `meaningfulDataLine`; `providers/trae` `parseSessionUsageDetailed`, `sessionUsageCache.flushSessionUsagePersist` | Map-shaped decoders kept beside the typed production decoder so tests can cross-check the same frame; the live path never calls them | Yes (test oracle) |
| Dial-guard pinning seams | `providers.pinCloudRequest`, `providers/custom.pinCustomBaseRequest` | The exported guards call the unexported pin; only tests reference it directly because production enters through the exported surface | Yes (test seam) |
| Provider Spec fixtures | `providerspec.LoadFile`, `NewRegistry`, `Registry.Register/Get/List` | Fixture loader used by conformance/spec tests; runtime uses the embedded registry | Yes |
| Proxy compatibility facade | `internal/proxy.NewTransport` and sibling helpers | Package doc promises compatibility for callers migrated to `core/transport` | Yes |
| Credential upgrade contract | `providers/custom.SpecCredentialFormat`, `SpecEnvelope`, `LoadCredentialPayload`, `upgradeCredentialPayload` | Dual-read/upgrade fixture exercised by `spec_upgrade_test.go` and referenced by `docs/CONTRACT.md` | Yes |
| Cross-package parity hooks | `providers/trae.PrepareBodyObj`, `providers/workbuddy.PrepareBodyObj` | Adapter hooks tests compare Spec output against the legacy map prepare helpers | Yes |
| Updater test injection | `update.Coordinator.ReplaceJob` | Lets API tests place a coordinator into a chosen update state without a live updater | Yes |
| Runtime/versionfeed test seams | `runtime.PersistRetryBackoff`, `runtime.StarterEnv`, `runtime.QoderRuntimeSpec`; `versionfeed.SourceFunc.Latest`, `WithTTL`, `IsVerified`, `Manager.Snapshot` | Thin accessors/adapters used by runtime and versionfeed tests to observe timing, process env, and feed verification state | Yes |

Anything outside these classes is debt. Do **not** bulk-delete from a raw
`deadcode` dump; delete in a focused change with package tests, and move
same-package test-only helpers into `_test.go` files instead of keeping them in
production files.

```bash
# Production lint that must stay clean:
staticcheck ./...

# Optional inventory (only the allowlisted classes above should remain):
deadcode -test=false ./cmd/...
```