---
id: cli2api-contract
title: Public Contract Freeze (v2)
scope: [gateway, console, credentials, config]
status: canonical
read-when: changing public HTTP surfaces, model ID syntax, credentials, or env names
summary: Frozen external contract for the v2 dual-stack rewrite. Paths and shapes must not break without a migration note.
related: [docs/ARCHITECTURE_SUMMARY.md, docs/MIGRATION.md, AGENTS.md]
last-updated: 2026-12-17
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

Frozen path prefixes: `/api/overview`, `/api/live`, `/api/system/*`, `/api/keys`, `/api/aggregations`, `/api/models`, `/api/providers`, `/api/provider-settings`, `/api/accounts`, `/api/logs`, `/api/usage`, `/api/chat`, `/api/events`. Method/parameter/response shapes stay compatible; additive fields are allowed.

## Model ID syntax

- `provider/model`
- `provider-cn/model`, `provider-gl/model`, `provider-auto/model`
- `custom/...` for custom endpoints

## Credentials

All existing `CredentialFormats` remain readable. `custom-api-v1` is dual-read with `provider-spec-v1` (write upgrades). Export/import bundles must round-trip.

## Config

`.env` variable names, Docker volume layout, and admin key bootstrap stay stable. Engine switches are accepted for old deploy files but are no-ops: runtime is always ModeV2 (see `docs/MIGRATION.md`):

- `CLI2API_ENGINE=legacy|shadow|v2` (accepted, always ModeV2)
- `CLI2API_ENGINE_<PROVIDER>` (ignored, always ModeV2)
- `CLI2API_ENGINE_PCT` (ignored, always ModeV2)
