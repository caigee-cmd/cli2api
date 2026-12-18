---
id: cli2api-v2-trichrome
title: v2 Package Trichrome (keep / rewrite / delete)
scope: [backend]
status: working
read-when: migrating packages onto internal/core
summary: W2 deliverable — package disposition for the v2 rewrite.
last-updated: 2026-12-18
---

# Trichrome

| Package | Disposition | Notes |
|---------|-------------|-------|
| `internal/executor` | rewrite → `core/route` + `core/policy` prepare | Pool/classify move; prepare becomes policy |
| `internal/translate` | rewrite → `core/codec` + ingress overlay | `codec/legacy` bridge deleted (W22) |
| `internal/providers/*` | keep business + Adapter impl | Login/quota/chat IO stay here; Spec+Hooks + `RegisterProviders` live under `adapters/<id>` (accepted trichrome boundary) |
| `internal/gateway` | rewrite (thin) | HTTP auth + Relay* orchestration; SSE framing / OpenAI delta+usage parsers in `core/stream`; classify/cooldown already delegated to executor |
| `internal/proxy` | rewrite → `core/transport` | Parse/NewTransport/Effective/Redact/`TransportCache` live in `core/transport`; `internal/proxy` is a thin re-export facade |
| `internal/store` | keep | Additive migrations only |
| `internal/accounts` | keep | Slim later |
| `internal/console` | keep (freeze HTTP) | No fork |
| `internal/runtime` | keep | Do not touch Qoder child lifecycle |
| `internal/api` | keep shell | Test facade only |
| `internal/server` | keep shell | Route table frozen |
| `internal/control` | partial rewrite | Aggregation compile (`CompilePipeline` / `CollectPipeline` / `ClassifierTargets`) lives in `core/route`; seat types stay in `accounts` |
| `internal/policy` (shadow) | merge → `core/policy` | Invent shadow lives in `core/policy`; `internal/policy` is a thin re-export facade |
| `internal/providerspec` | keep (new) | D13 Spec runtime |
| `internal/conformance` | keep (new) | C1–C8 |
| `internal/adapters/*` | keep (new) | Spec+Hooks shells |
| `internal/core/*` | keep (new) | IR/codec/policy/transport/registry/route/usage/stream |
