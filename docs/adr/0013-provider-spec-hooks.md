# ADR 0013 — Provider Spec + Hooks (D13)

## Status

Accepted (v2.0 Gate0+)

## Context

Nineteen in-process adapters plus Custom duplicated descriptor metadata, outbound invent, and transport. A full rewrite of ~93k lines of login/quota knowledge is unnecessary; wiring and transforms are the architecture problem.

## Decision

Each supplier is **Spec (YAML data) + Hooks (code)**. Built-ins embed Spec in `internal/adapters/<id>/spec.yaml`; Custom stores the same shape. Transforms register in `internal/core/policy` with Class Protocol or Compat only — Operator/invent cannot be constructed. All providers share codec/transport/route. Conformance C1–C8 is one suite run N times.

## Consequences

- New suppliers prefer Spec-only (R2).
- Custom upgrades `custom-api-v1` → `provider-spec-v1` without breaking imports.
- Dual-stack `CLI2API_ENGINE` enables gray and one-line rollback. (Superseded 2026-12-18: the dual-stack was retired; `CLI2API_ENGINE*` is a no-op and Spec+Hooks prepare plus `SelectStateful` are exclusive ModeV2 — see `docs/MIGRATION.md`.)
