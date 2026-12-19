---
id: cli2api-perf-archive
title: Perf archive (bench + pprof)
scope: [build, validate]
status: canonical
read-when: capturing hot-path bench or pprof evidence after routing / prepare / stream changes
summary: How to record bench baselines and local pprof archives; profiles stay out of git.
related: [docs/DEVELOPMENT.md]
last-updated: 2026-12-19
---

# Perf archive

Bench numbers in [`docs/DEVELOPMENT.md`](DEVELOPMENT.md) are the published baseline. Local CPU/heap profiles are **not** committed; write them under `artifacts/perf/` (gitignored).

## Bench (reference)

```bash
go test ./internal/executor -bench=BenchmarkPickRoute -benchmem -count=1
go test ./internal/core/route -bench=BenchmarkSelect -benchmem -count=1
go test ./internal/accounts -bench='BenchmarkCanonicalModelID|BenchmarkNormalizeModelName' -benchmem -count=1
go test ./internal/adapters/workbuddy -bench=BenchmarkPrepareBodyObj -benchmem -count=1
```

Re-measure after edits that touch CanonicalModelID / PickRoute / SelectStateful / Spec+Hooks prepare. Update the reference block in `docs/DEVELOPMENT.md` when the delta is intentional and stable.

## pprof archive (local)

```bash
mkdir -p artifacts/perf
# CPU: short PickRoute bench with profile
# Use absolute -cpuprofile/-memprofile paths (go test may otherwise write beside the package).
PROF_DIR="$PWD/artifacts/perf"
go test ./internal/executor -bench=BenchmarkPickRouteRoundRobin -benchtime=2s \
  -cpuprofile="$PROF_DIR/pickroute.cpu.prof" -count=1
go tool pprof -top "$PROF_DIR/pickroute.cpu.prof" | head -n 40 > "$PROF_DIR/pickroute.cpu.top.txt"

# Heap (optional)
go test ./internal/core/route -bench=BenchmarkSelectWRR -benchtime=2s \
  -memprofile="$PROF_DIR/select.mem.prof" -count=1
go tool pprof -top "$PROF_DIR/select.mem.prof" | head -n 40 > "$PROF_DIR/select.mem.top.txt"
```


Keep `*.prof` / `*.top.txt` local. Paste a short top-N summary into a PR only when arguing a perf regression or win.

## deadcode semantics

`deadcode -test=false ./cmd/...` (production roots from `cmd/server`) will list adapters Hooks, `internal/api` test-facade aliases, and other intentionally unreachable symbols. That is **not** deleted-package debt. Expected prefixes: see [`docs/deadcode-allowlist.md`](deadcode-allowlist.md). Prefer `staticcheck ./...` (must stay clean) for unused production code.
