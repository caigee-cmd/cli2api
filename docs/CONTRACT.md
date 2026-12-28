---
id: cli2api-contract
title: Public Contract Freeze (v2)
scope: [gateway, console, credentials, config]
status: canonical
read-when: changing public HTTP surfaces, model ID syntax, credentials, or env names
summary: Frozen external contract for the v2 dual-stack rewrite. Paths and shapes must not break without a migration note.
related: [docs/ARCHITECTURE_SUMMARY.md, docs/MIGRATION.md, AGENTS.md]
last-updated: 2026-12-26
---

# Public Contract Freeze

Automated checks live in `internal/contract`. Changes that alter listed surfaces must update this file and the tests in the same PR.

## Gateway

| Method | Path | Notes |
|--------|------|-------|
| GET, HEAD | `/v1/models` | OpenAI models list; `Cache-Control: no-store`, varies on `Authorization` / `X-Api-Key` |
| POST | `/v1/chat/completions` | OpenAI chat; SSE when `stream=true` |
| POST | `/v1/messages` | Anthropic messages; SSE when streaming |
| POST | `/v1/responses` | OpenAI responses |
| POST | `/v1/embeddings` | OpenAI embeddings; only adapters that implement embeddings, never a chat fallback |
| GET | `/v1beta/models` | Gemini model list |
| POST | `/v1beta/models/{model}:generateContent` | Gemini unary; the model may contain dots and slashes |
| POST | `/v1beta/models/{model}:streamGenerateContent` | Gemini streaming |

Frozen: path strings, top-level error JSON shape (`error.message` / `type` / `code` where present), SSE event names and `[DONE]` terminator, `include_usage` final usage packet. Any other `/v1/*` path answers `404 unknown_endpoint` as JSON, never as console HTML; an unknown `/v1beta/models/...` action answers the Google envelope with reason `unknown_endpoint`.

### Gateway authentication

Credentials are read from `Authorization: Bearer <key>`, `x-api-key`, or `x-goog-api-key`. The Gemini `?key=` query credential is accepted only on `/v1` and `/v1beta` paths and only when exactly one `key` parameter is present. Missing or invalid credentials answer `401` in the envelope of the requested protocol.

### Error envelopes

| Protocol | Shape |
|----------|-------|
| OpenAI (`/v1/*` except messages) | `{"error":{"message","type","code"}}` |
| Anthropic (`/v1/messages`) | `{"type":"error","error":{"type","message"}}` |
| Gemini (`/v1beta/*`) | `{"error":{"code","type","message","status","details":[{"@type","reason"}]}}` |

Every gateway error carries `X-CLI2API-Error-Source: gateway` or `upstream`, so a client can tell a local rejection from a provider answer. `OPTIONS` preflight on gateway paths answers `204` with the CORS headers.

## Console (representative; full list in `internal/server/router.go`)

Versioned path prefixes: `/api/v1/*` are the preferred console contract. The legacy `/api/*` prefixes below remain accepted for one compatibility window: `/api/overview`, `/api/live`, `/api/system/*`, `/api/keys`, `/api/aggregations`, `/api/models`, `/api/providers`, `/api/provider-settings`, `/api/accounts`, `/api/logs`, `/api/usage`, `/api/chat`, `/api/events`. Console responses advertise `X-CLI2API-API-Version: 1`; requests may send the same header. An unsupported version answers `400 unsupported_api_version`. Method/parameter/response shapes stay compatible within a version; additive fields are allowed.

Console routes accept header credentials only: a `?key=` query credential never authenticates them. A valid non-console key answers `403 console_key_required`.

### Request metric totals

`/api/logs/stats` and `/api/logs/usage` expose `totals.success_rate` and `totals.completion_rate`:

- `success_rate` keeps its historical per-endpoint meaning. Stats divides fully completed requests by all requests; usage divides all non-error requests by all requests, so incomplete and canceled rows count as successes there.
- `completion_rate` is the shared definition: completed requests over the requests the client did not cancel. It is `0` when every request in the window was canceled.
- `/api/logs/usage` totals also publish `ok`, `incomplete`, and `canceled` counts next to the existing `requests` and `errors`.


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
