---
id: cli2api-development
title: Development
scope: [build, validate, release]
status: canonical
read-when: 本地构建 / 跑测试 / 发布维护者版本时
summary: 本地构建与校验命令，以及维护者发布流程（workflow_dispatch、unreleased fragments、归档 PR）。
related: [CONTRIBUTING.md, docs/ARCHITECTURE_SUMMARY.md]
last-updated: 2026-12-18
---

# Development

Repository rules, layering constraints, and validation checklists live in
[CONTRIBUTING.md](../CONTRIBUTING.md). This page covers the local build loop
and the maintainer release workflow.

## Requirements

Go `1.25.6+`, Node.js `22+`, npm, and Docker for container development.

## Validate

```bash
# Go API
go test ./internal/app -run 'TestImportConstraints|TestDutyBoundaries' -count=1
go test ./...
go test -race ./...   # needs gcc on PATH (Windows: winget WinLibs; bin often under %LOCALAPPDATA%\Microsoft\WinGet\Packages\BrechtSanders.WinLibs.*/mingw64/bin)
go vet ./...
staticcheck ./...     # expect clean
# deadcode from cmd/server roots lists adapters/api facade hooks by design — docs/deadcode-allowlist.md

# Hot-path benches (routing + prepare + ingress + session affinity + SSE; keep when touching these paths)
go test ./internal/executor -bench=BenchmarkPickRoute -benchmem -count=1
go test ./internal/core/route -bench=BenchmarkSelect -benchmem -count=1
go test ./internal/accounts -bench='BenchmarkCanonicalModelID|BenchmarkNormalizeModelName' -benchmem -count=1
go test ./internal/adapters/workbuddy -bench=BenchmarkPrepareBody -benchmem -count=1
go test ./internal/adapters/kimi -bench=BenchmarkPrepareBodyKimi -benchmem -count=1
go test ./internal/translate -bench='BenchmarkParse|BenchmarkContentSessionSeed|BenchmarkPrefixSessionSeed' -benchmem -count=1
go test ./internal/executor -bench='BenchmarkSessionKeyFor|BenchmarkShardKeyFor' -benchmem -count=1
go test ./internal/gateway -bench='Benchmark(RelayOpenAIStream|AnthropicStreamConversion)' -benchmem -count=1

# Reference numbers (windows/amd64, i5-12500, 2026-12-19 local run; re-measure after hot-path edits):
#   BenchmarkPickRouteRoundRobin        ~27 µs/op   ~19.2 KB   8 allocs
#   BenchmarkPickRoutePreferAccount     ~0.6 µs/op  ~704 B     1 alloc
#   BenchmarkPickRouteWeightedRoundRobin ~30 µs/op  ~22.8 KB   13 allocs
#   BenchmarkPickRouteAdaptive          ~30 µs/op   ~20.8 KB   11 allocs
#   BenchmarkSelectWRR                  ~2.3 µs/op  ~5.1 KB    4 allocs
#   BenchmarkSelectFEFO                 ~3.9 µs/op  ~9.9 KB    5 allocs
#   BenchmarkSelectRoundRobin           ~1.5 µs/op  ~5.1 KB    4 allocs
#   BenchmarkSelectAdaptive             ~2.0 µs/op  ~5.8 KB    7 allocs
#   BenchmarkSelectLeastBusy            ~1.6 µs/op  ~5.1 KB    4 allocs
#   BenchmarkCanonicalModelID           ~103 ns/op  72 B       3 allocs (non-canonical input)
#   BenchmarkCanonicalModelIDCanonical  ~5.6 ns/op  0 B        0 allocs
#   BenchmarkNormalizeModelName         ~10.7 ns/op 0 B        0 allocs
#   BenchmarkPrepareBodyLegacy          ~22.5 µs/op ~13.6 KB   276 allocs
#   BenchmarkPrepareBodyV2              ~24.2 µs/op ~15.4 KB   282 allocs
#   BenchmarkPrepareBodyObjLegacy       ~3.2 µs/op  ~3.3 KB    24 allocs
#   BenchmarkPrepareBodyObjV2           ~2.8 µs/op  ~3.3 KB    24 allocs
#   BenchmarkPrepareBodyKimi            ~14 µs/op   ~7.3 KB    151 allocs (4 transforms)
#   BenchmarkParseChat                  ~48 µs/op   ~25 KB     199 allocs (20-message body)
#   BenchmarkParseMessages              ~48 µs/op   ~16 KB     99 allocs (20-message body)
#   BenchmarkParseResponses             ~127 µs/op  ~57 KB     133 allocs (input array, IR overlay no-op fast path)
#   BenchmarkContentSessionSeed         ~2.8 µs/op  ~1.3 KB    10 allocs
#   BenchmarkPrefixSessionSeed          ~2.0 µs/op  ~1.0 KB    9 allocs
#   BenchmarkSessionKeyFor              ~188 ns/op  176 B      3 allocs (explicit session header)
#   BenchmarkSessionKeyForHeader        ~194 ns/op  176 B      3 allocs (header-only fast path)
#   BenchmarkSessionKeyForContentSeed   ~2.1 µs/op  ~1.2 KB    12 allocs (content-derived key)
#   BenchmarkShardKeyFor                ~1.5 µs/op  ~841 B     11 allocs
#   BenchmarkRelayOpenAIStream          ~1.2 ms/op  ~643 KB    9944 allocs (201 SSE events + usage + [DONE])
#   BenchmarkAnthropicStreamConversion  ~1.95 ms/op ~1.10 MB   16411 allocs

# Local pprof archive (gitignored): docs/PERF.md → artifacts/perf/
# CLI2API_ENGINE is a no-op ModeV2 env: docs/MIGRATION.md
# codec/legacy removed (W22); remaining checklist: docs/v2-delete-checklist.md

# Qoder child runtime
(cd worker && npm ci && npm test)

# Console
(cd frontend && npm ci && npm test && npm run build && npm run lint)
git diff --check
```


After frontend changes, run `npm run sync` to update the static assets embedded by Go:

```bash
cd frontend
npm run sync
```

`vite build` writes `frontend/dist`. The Go binary embeds `internal/webui/static`. Shipping a console change without `sync` leaves the previous hashed bundle in the image. Commit the new `index-*.js` / `index-*.css` and `index.html` in the same change; Git will show the old hashed files as deletions.

Build and start the container from source:

```bash
cd deploy
docker compose up -d --build
```

## Maintainer release

Do not create or push version tags by hand. The tag, GitHub Release, updater assets, and GHCR image aliases all come from one serialized `workflow_dispatch` on `main`.

### Before you run it

1. `main` is the commit you want to ship. The workflow waits for CI on that exact SHA.
2. `changelog/unreleased/` has bilingual fragment files for every user-facing change on `main` since the last published tag. The workflow concatenates those files into the GitHub Release and the console System page. `validate` allows an empty unreleased directory; `extract-for-release` fails if it is empty and the new version heading does not already exist.
3. Do not archive fragments or edit `CHANGELOG.md` yourself before the run. The workflow reads `changelog/unreleased/` first; archive only after the tag is public, through the pull request the workflow opens.
4. Do not ship a change that edits the SQL bytes of an already-applied SQLite migration. Existing databases panic on boot with `checksum mismatch`, and the host updater rolls back. Append a new numbered entry in `internal/store/migrations.go`; the public architecture map is in `docs/ARCHITECTURE_SUMMARY.md`.

```bash
gh workflow run release.yml --ref main
```

You can also use **Actions → Release → Run workflow**.

The workflow calculates the next patch from the latest published stable release, creates an invisible draft, builds six checksum-verified updater binaries plus `cli2api-updater_checksums.txt`, publishes `linux/amd64` + `linux/arm64` images, then makes the GitHub Release latest and moves `latest` / series aliases. Console update checks ignore drafts, so a failed pre-publication run stays invisible.

### After it publishes

The `changelog` job opens a `docs: archive changelog for v0.x.y` pull request. It copies the published GitHub Release body under `## 0.x.y - YYYY-MM-DD` and deletes only the `changelog/unreleased/` files that existed at the tagged commit. Fragments merged after the tag stay unpublished.

Merge that PR. Do not re-run `release.yml` to archive notes — a second run would mint the next patch. Treat a missing archive PR as the thing to fix, not a red `publish` / `aliases` job.

If required checks do not start on the bot PR (the default Actions token cannot retrigger workflows), push an empty commit to that branch from a local checkout.

If this checkout cannot switch to `main` because another worktree already has it, merge with the GitHub API instead of `git checkout main`:

```bash
gh api -X PUT repos/caigee-cmd/cli2api/pulls/<n>/merge -f merge_method=merge
```

Expected artifacts for a published tag:

| Kind | Names |
|------|--------|
| GitHub Release assets (7) | six `cli2api-updater_{os}_{arch}` binaries and `cli2api-updater_checksums.txt` |
| GHCR (`ghcr.io/caigee-cmd/cli2api`) | `v0.x.y`, `0.x.y`, series (`0.2`), `latest`, all the same multi-arch digest |

If a **pre-publication** job fails (`prepare` / `assets` / `draft` / `image` / `promote`), use **Re-run failed jobs** on the same run. The draft remains unpublished. Do not create the tag locally while that draft exists.
