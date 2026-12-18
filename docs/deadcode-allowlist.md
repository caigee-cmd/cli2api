---
id: cli2api-deadcode-allowlist
title: deadcode expected unreachable prefixes
scope: [build, validate]
status: canonical
read-when: interpreting deadcode output from cmd/server roots
summary: Symbols deadcode reports from production roots that are intentional facades / Spec hooks, not deleted-package debt.
related: [docs/DEVELOPMENT.md, docs/PERF.md, docs/REFACTORING.md]
last-updated: 2026-12-18
---

# deadcode allowlist (semantics)

`deadcode` answers “unreachable from these roots,” not “safe to delete.” From `./cmd/server` (and often `./...` without tests), the following remain expected:

| Prefix / pattern | Why it looks dead | Keep? |
|------------------|-------------------|-------|
| `internal/adapters/*/hooks.go` Spec Hooks / `PrepareBody` / `Identity` | Loaded via `adapters.LoadBuiltins` + registry reflection / interface satisfaction; not always a direct call edge from `cmd/server` | Yes |
| `internal/api` facade aliases (`gateway_aliases.go`, `api.New`) | Test-only compatibility shell; production uses `app.New` | Yes (test facade) |
| `internal/providerspec` / conformance helpers only referenced from tests | Fixture / C1–C8 guards | Yes |
| Identity `PrepareBody` paths on typed-builder adapters | Contract-guarded identity; exercised by conformance tests | Yes |

Do **not** bulk-delete from a raw `deadcode` dump. If a symbol is outside these classes and truly unused, delete it in a focused change with package tests.

```bash
# Production lint that must stay clean:
staticcheck ./...

# Optional inventory (expect allowlisted noise):
deadcode -test=false ./cmd/server ./internal/...
```
