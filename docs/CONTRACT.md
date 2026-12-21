---
id: cli2api-contract
title: Public Contract Freeze (v2)
scope: [gateway, console, credentials, config]
status: canonical
read-when: changing public HTTP surfaces, model ID syntax, credentials, or env names
summary: Frozen external contract for the v2 dual-stack rewrite. Paths and shapes must not break without a migration note.
related: [docs/ARCHITECTURE_SUMMARY.md, docs/MIGRATION.md, AGENTS.md]
last-updated: 2026-12-21
---

# Public Contract Freeze

Automated checks live in `internal/contract`. Changes that alter listed surfaces must update this file and the tests in the same PR.

## Gateway (4)

| Method | Path | Notes |
|--------|------|-------|
| GET | `/v1/models` | OpenAI models list |
| POST | `/v1/chat/completions` | OpenAI chat; SSE when `stream=true` |
| POST | `/v1/messages` | Anthropic messages; SSE when streaming |
| POST | `/v1/responses` | OpenAI responses |

Frozen: path strings, top-level error JSON shape (`error.message` / `type` / `code` where present), SSE event names and `[DONE]` terminator, `include_usage` final usage packet.

## Console (representative; full list in `internal/server/router.go`)

Versioned path prefixes: `/api/v1/*` are the preferred console contract. The legacy `/api/*` prefixes below remain accepted for one compatibility window: `/api/overview`, `/api/live`, `/api/system/*`, `/api/keys`, `/api/aggregations`, `/api/models`, `/api/providers`, `/api/provider-settings`, `/api/accounts`, `/api/logs`, `/api/usage`, `/api/chat`, `/api/events`. Console responses advertise `X-CLI2API-API-Version: 1`; requests may send the same header. Method/parameter/response shapes stay compatible within a version; additive fields are allowed.

## Model ID syntax

- `provider/model`
- `provider-cn/model`, `provider-gl/model`, `provider-auto/model`
- `custom/...` for custom endpoints

## Credentials

Existing credential formats remain readable by their owning adapters. Custom
endpoints use `custom-api-v1` for production read/write;
`providers/custom.LoadCredentialPayload` can also decode `provider-spec-v1`
envelopes (original bytes preserved under `legacy`), but the production custom
adapter and save path do not yet write or load that format. Export/import
bundles must round-trip.

## Config

`.env` variable names, Docker volume layout, and admin key bootstrap stay stable. Engine switches are accepted for old deploy files but are no-ops: runtime is always ModeV2 (see `docs/MIGRATION.md`):

- `CLI2API_ENGINE=legacy|shadow|v2` (accepted, always ModeV2)
- `CLI2API_ENGINE_<PROVIDER>` (ignored, always ModeV2)
- `CLI2API_ENGINE_PCT` (ignored, always ModeV2)
