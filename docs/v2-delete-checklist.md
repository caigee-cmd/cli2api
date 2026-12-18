---
id: cli2api-v2-delete-checklist
title: W22 legacy deletion checklist
status: working
read-when: cutting over remaining dual-stack surfaces after codec/legacy removal
---

# W22 delete checklist

## Done

1. ~~Remove `internal/core/codec/legacy`~~ — gateway ingress is exclusive IR via `translate.ParseChat` / `ParseMessages` / `ParseResponses` (`codec.Decode*` + overlay). Operator skipped the ≥48h gray gate by explicit request.

## Remaining (not codec/legacy)

2. Retire invent paths already no-op in `executor.ApplyModelContextDefaults` (done; keep tests)
3. ~~Route final pick uses `SelectStateful`~~ (exclusive for mapped strategies; not gated on ENGINE); transport Factory already live
4. ~~Adapter assembly via `adapters.RegisterProviders`~~ — app/console/control no longer import concrete `providers/*`; business login/quota/chat stays in providers, Adapter registration and Custom usage reexports live under `internal/adapters`
5. ~~Cross-seat aggregation walk~~ — `core/route.OrderSeats` / `WalkSeats`; executor injects Pool metrics only
6. ~~`staticcheck ./...` clean~~ — verified green. `deadcode` still lists adapters Hooks / `internal/api` facade / test-only helpers as unreachable from `cmd/server` (expected; not deleted-package debt)
7. Keep `internal/runtime` Qoder child process path intact

Outbound Spec+Hooks prepare is exclusive (always runs). `CLI2API_ENGINE` is a no-op compatibility env (always ModeV2; no DiffBodies / `[route-shadow]`). Ingress and route final pick remain exclusive IR / `SelectStateful`.
