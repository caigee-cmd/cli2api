---
id: cli2api-v2-trichrome
title: v2 Package Trichrome (keep / rewrite / delete)
scope: [backend]
status: working
read-when: migrating packages onto internal/core
summary: W2 deliverable — package disposition for the v2 rewrite.
last-updated: 2026-12-17
---

# Trichrome

| Package | Disposition | Notes |
|---------|-------------|-------|
| `internal/executor` | rewrite → `core/route` + `core/policy` prepare | Pool/classify move; prepare becomes policy |
| `internal/translate` | rewrite → `core/codec` + `codec/legacy` bridge | Delete bridge at W22 |
| `internal/providers/*` | rewrite → `adapters/<id>` Spec+Hooks | Business login/quota stays, rewired |
| `internal/gateway` | rewrite (thin) | Auth + bind only |
| `internal/proxy` | rewrite → `core/transport` | Effective/TransportCache merge |
| `internal/store` | keep | Additive migrations only |
| `internal/accounts` | keep | Slim later |
| `internal/console` | keep (freeze HTTP) | No fork |
| `internal/runtime` | keep | Do not touch Qoder child lifecycle |
| `internal/api` | keep shell | Test facade only |
| `internal/server` | keep shell | Route table frozen |
| `internal/control` | partial rewrite | Aggregation compile → `core/route` |
| `internal/policy` (shadow) | merge → `core/policy` | Invent shadow retained |
| `internal/providerspec` | keep (new) | D13 Spec runtime |
| `internal/conformance` | keep (new) | C1–C8 |
| `internal/adapters/*` | keep (new) | Spec+Hooks shells |
| `internal/core/*` | keep (new) | IR/codec/policy/transport/registry/route/usage |
