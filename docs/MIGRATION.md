---
id: cli2api-v2-migration
title: v2 Migration Guide
scope: [ops, backend]
status: canonical
read-when: enabling CLI2API_ENGINE, rolling back, or reading migration cards
summary: Spec+Hooks exclusive cutover notes; CLI2API_ENGINE retained as a no-op compatibility env.
related: [docs/CONTRACT.md, docs/v2-trichrome.md, docs/migration-cards/]
last-updated: 2026-12-19
---

# v2 Migration

## Engine switches

| Variable | Values | Meaning |
|----------|--------|---------|
| `CLI2API_ENGINE` | `legacy` / `shadow` / `v2` | Accepted for old deploy files; runtime always ModeV2 |
| `CLI2API_ENGINE_<PROVIDER>` | same | Ignored (always ModeV2) |
| `CLI2API_ENGINE_PCT` | `0`–`100` | Ignored (always ModeV2) |

Outbound Spec+Hooks prepare and `SelectStateful` final pick are **exclusive**. There is no DiffBodies / `[route-shadow]` dual-stack observe. `CLI2API_ENGINE*` remains readable so old env files do not break process start.

`app.New` always calls `adapters.LoadBuiltins` (Spec registry + transform/`SetEnginePrepare` init) and `adapters.RegisterProviders`.

Gateway ingress (W22 done — `internal/core/codec/legacy` removed):
- `/v1/chat/completions` → `translate.ParseChat` (wire unmarshal + `codec.DecodeChat` ClientParams overlay)
- `/v1/messages` → `translate.ParseMessages` (wire unmarshal + `codec.DecodeMessages` overlay; system/thinking/stop_sequences from Extras)
- `/v1/responses` → `translate.ParseResponses` (`ParseNativeResponses` + `DecodeResponses` overlay via `RebuildNativeResponses`; unknown top-level keys keep original `RawMessage`)

Egress: in-process providers (including Qoder Direct/qauth) obtain proxied `*http.Client` from `core/transport.Default().ClientWithBase` — the shared keep-alive pool and proxy cache live in `internal/core/transport`.

Routing: `executor.Pool.PickRoute` still owns candidate filtering (cooldown / region / FEFO). Final pick for Prefer / least_busy / fill-first / WRR / RR / FEFO / adaptive / aggregation-priority always goes through `core/route.SelectStateful` (exclusive). Cross-seat aggregation ordering/walk uses `core/route.OrderSeats` / `WalkSeats` (executor injects Pool metrics only).

## Production prepare seams (live chat)

| Provider | Live outbound path | Spec+Hooks | Notes |
|----------|--------------------|------------|-------|
| workbuddy | `prepareBodyObj` (typed + raw) | exclusive via `ApplyOutboundMap` | Gate0 |
| trae | `prepareBodyObj` + `sceneFor` | exclusive; scene preserved | Gate0+; PrimaryScene default |
| custom | OpenAI raw + identity Spec | `openaicompat.PrepareLive` | transform_profile=none; `openaicompat` Spec+Hooks reused for the OpenAI raw path |
| kimi / zhipu / freemilk / opencode | typed `buildChatBody` + raw | `MaybePrepareJSON` after marshal (always) | Seams installed via adapter init |
| openaicompat package | shared PrepareChatBody | exclusive PrepareLive / per-provider | |
| qoder / codex / meta / codearts / … | typed builders / COSY | identity by contract | Empty `TransformIDs` + `IdentityTypedBuilder`; no invent OpenAI transforms |

## Provider business boundary

Login, quota, and upstream chat IO stay in `internal/providers/*`. Spec YAML, Hooks, and `RegisterProviders` live under `internal/adapters`. app/console/control must not import concrete provider packages. See `docs/v2-trichrome.md`.

## Migration cards

Per-provider checklists live in [`docs/migration-cards/`](migration-cards/). Gate0 anchors: `workbuddy`, `custom`.

## Conformance

```bash
go test ./internal/conformance -count=1
```

C1–C8 fixture mode marks `live:false` when no account matrix is available (R4).

## Custom credentials

- Read (production): `custom-api-v1`; the custom client decodes the credential payload directly.
- `providers/custom.LoadCredentialPayload` can also decode `provider-spec-v1` envelopes (original bytes preserved under `legacy`), but this helper is currently exercised by `spec_upgrade_test.go` only; the production custom client and save path still use `custom-api-v1`.
- Write (production): `custom-api-v1` via `Credential.Encode()`. `upgradeCredentialPayload` is unexported and test-only.
- `conformance.LightSave` (`C1`/`C5`/`C8`) exists and is tested, but the production save path does not call it.
