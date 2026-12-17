---
id: cli2api-v2-migration
title: v2 Migration Guide
scope: [ops, backend]
status: canonical
read-when: enabling CLI2API_ENGINE, rolling back, or reading migration cards
summary: Dual-stack engine switches, gray rollout, and rollback for the Spec+Hooks rewrite.
related: [docs/CONTRACT.md, docs/v2-trichrome.md, docs/migration-cards/]
last-updated: 2026-12-17
---

# v2 Migration

## Engine switches

| Variable | Values | Meaning |
|----------|--------|---------|
| `CLI2API_ENGINE` | `legacy` (default), `shadow`, `v2` | Process default |
| `CLI2API_ENGINE_<PROVIDER>` | same | Per-provider override (e.g. `CLI2API_ENGINE_WORKBUDDY=shadow`) |
| `CLI2API_ENGINE_PCT` | `0`–`100` | Request-hash share for shadow/v2 |

Rollback is one env change: `CLI2API_ENGINE=legacy`. v2 only writes additive tables; old tables stay readable.

## Migration cards

Per-provider checklists live in [`docs/migration-cards/`](migration-cards/). Gate0 anchors: `workbuddy`, `custom`.

## Conformance

```bash
go test ./internal/conformance -count=1
```

C1–C8 fixture mode marks `live:false` when no account matrix is available (R4).

## Custom credentials

- Read: `custom-api-v1` and `provider-spec-v1`
- Write: prefer `provider-spec-v1` (legacy payload preserved under `legacy`)
- Save path runs light conformance (`C1`/`C5`/`C8`)
