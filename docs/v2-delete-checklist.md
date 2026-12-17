---
id: cli2api-v2-delete-checklist
title: W22 legacy deletion checklist
status: working
read-when: cutting over ENGINE=v2 at 100% and removing dual-stack
---

# W22 delete checklist (do not run until gray gates pass)

Only after `CLI2API_ENGINE=v2` + `PCT=100` for ≥48h and G8 metrics:

1. Remove `internal/core/codec/legacy`
2. Retire invent paths already no-op in `executor.ApplyModelContextDefaults`
3. Point gateway exclusively at `core/codec` + `core/route` + `core/transport`
4. Move remaining `internal/providers/*` business hooks behind `internal/adapters/*` only
5. `deadcode` / `staticcheck` clean on deleted packages
6. Keep `internal/runtime` Qoder child process path intact

Until then: dual-stack stays; this file is the deletion gate, not a deletion order.
