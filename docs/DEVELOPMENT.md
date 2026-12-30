---
id: cli2api-development
title: Development
scope: [build, validate, release]
status: canonical
read-when: 本地构建 / 跑测试 / 发布维护者版本时
summary: 本地构建与校验命令，以及维护者发布流程（workflow_dispatch、unreleased fragments、归档 PR）。
related: [CONTRIBUTING.md, docs/ARCHITECTURE_SUMMARY.md]
last-updated: 2026-12-29
---

# Development

Repository rules, layering constraints, and validation checklists live in
[CONTRIBUTING.md](../CONTRIBUTING.md). This page covers the local build loop
and the maintainer release workflow.

## Requirements

Go `1.26.12+`, Node.js `22+`, npm, and Docker for container development.

## Validate

```bash
# Go API
go test ./internal/app -run 'TestImportConstraints|TestDutyBoundaries' -count=1
go test ./...
go test -race ./...   # needs gcc on PATH (Windows: winget WinLibs; bin often under %LOCALAPPDATA%\Microsoft\WinGet\Packages\BrechtSanders.WinLibs.*/mingw64/bin)
go vet ./...
gofmt -l cmd internal  # expect empty; CI fails on any listed file
staticcheck ./...     # expect clean
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...  # expect no reachable vulnerabilities
# deadcode from cmd/server roots lists adapters/api facade hooks by design — docs/deadcode-allowlist.md

# Hot-path benches (routing + prepare + ingress + session affinity + SSE; keep when touching these paths)
# CI compares pull requests with their base branch and pushes with the first parent.
go test ./internal/executor -bench='BenchmarkPickRoute|BenchmarkPool' -benchmem -count=1
go test ./internal/core/route -bench=BenchmarkSelect -benchmem -count=1
go test ./internal/accounts -bench='BenchmarkCanonicalModelID|BenchmarkNormalizeModelName' -benchmem -count=1
go test ./internal/adapters/workbuddy -bench=BenchmarkPrepareBody -benchmem -count=1
go test ./internal/adapters/kimi -bench=BenchmarkPrepareBodyKimi -benchmem -count=1
go test ./internal/translate -bench='BenchmarkParse|BenchmarkContentSessionSeed|BenchmarkPrefixSessionSeed' -benchmem -count=1
go test ./internal/executor -bench='BenchmarkSessionKeyFor|BenchmarkShardKeyFor' -benchmem -count=1
go test ./internal/gateway -bench='Benchmark(RelayOpenAIStream|AnthropicStreamConversion|ConversationID)' -benchmem -count=1
go test ./internal/translate -bench='BenchmarkSanitizeChatToolNames|BenchmarkNativeResponsesToolNames' -benchmem -count=1

# Reference numbers (windows/amd64, i5-12500, 2026-12-25 local run; re-measure after hot-path edits):
#   BenchmarkPickRouteRoundRobin        ~23 µs/op   ~24 B      1 alloc (cached provider/region, region fast path, index sort)
#   BenchmarkPickRoutePreferAccount     ~1.1 µs/op  ~896 B     1 alloc
#   BenchmarkPickRouteWeightedRoundRobin ~27 µs/op  ~32 B      2 allocs
#   BenchmarkPickRouteAdaptive          ~25 µs/op   ~24 B      1 alloc
#   BenchmarkPoolAcquireRelease64       ~42 ns/op   0 B        0 allocs (2026-12-29 remeasure, below account limit)
#   BenchmarkPoolMarkOK64               ~230 ns/op  32 B       2 allocs (O(1) byID lookup)
#   BenchmarkSelectWRR                  ~1.40 µs/op  0 B       0 allocs
#   BenchmarkSelectFEFO                 ~1.5 µs/op   0 B       0 allocs (2026-12-29 remeasure)
#   BenchmarkSelectRoundRobin           ~0.68 µs/op  0 B       0 allocs (2026-12-29 remeasure)
#   BenchmarkSelectAdaptive             ~1.03 µs/op  0 B       0 allocs
#   BenchmarkSelectLeastBusy            ~0.80 µs/op  0 B       0 allocs
#   BenchmarkCanonicalModelID           ~105 ns/op  72 B       3 allocs (non-canonical input)
#   BenchmarkCanonicalModelIDCanonical  ~5.6 ns/op  0 B        0 allocs
#   BenchmarkNormalizeModelName         ~11.4 ns/op 0 B        0 allocs
#   BenchmarkPrepareBodyLegacy          ~23 µs/op   ~13.6 KB   276 allocs
#   BenchmarkPrepareBodyV2              ~22 µs/op   ~14.3 KB   278 allocs
#   BenchmarkPrepareBodyObjLegacy       ~5.0 µs/op  ~3.8 KB    58 allocs
#   BenchmarkPrepareBodyObjV2           ~4.9 µs/op  ~3.8 KB    58 allocs
#   BenchmarkPrepareBodyKimi            ~13.5 µs/op ~7.2 KB    149 allocs (4 transforms)
#   BenchmarkParseChat                  ~49 µs/op   ~25 KB     199 allocs (20-message body)
#   BenchmarkParseMessages              ~46 µs/op   ~16 KB     99 allocs (20-message body)
#   BenchmarkParseResponses             ~125 µs/op  ~57 KB     133 allocs (input array, IR overlay no-op fast path)
#   BenchmarkContentSessionSeed         ~2.7 µs/op  ~1.3 KB    10 allocs
#   BenchmarkPrefixSessionSeed          ~1.9 µs/op  ~1.0 KB    9 allocs
#   BenchmarkSessionKeyFor              ~243 ns/op  176 B      3 allocs (explicit session header)
#   BenchmarkSessionKeyForHeader        ~223 ns/op  176 B      3 allocs (header-only fast path)
#   BenchmarkSessionKeyForContentSeed   ~2.2 µs/op  ~1.2 KB    12 allocs (content-derived key)
#   BenchmarkShardKeyFor                ~1.6 µs/op  ~841 B     11 allocs
#   BenchmarkRelayOpenAIStream          ~0.14 ms/op ~185 MB/s   250 allocs (201 SSE events + usage + [DONE]; single-pass error key scan, no double JSON validation, reused frame slice)
#   BenchmarkAnthropicStreamConversion  ~0.47 ms/op ~271 KB    2726 allocs (direct content_block_delta writer, no per-chunk Marshal)
#   BenchmarkConversationIDFromRequestHeaderBigBody ~12 us/op  32 B     2 allocs (128 KB body + session header; body not decoded)
#   BenchmarkConversationIDFromRequestBodyAlias     ~311 us/op 58 KB    29 allocs (same body, alias inside the payload)
#   BenchmarkSanitizeChatToolNamesPortable40        ~184 us/op 41.6 KB 542 allocs (typed probe decode; portable names are not re-encoded)
#   BenchmarkNativeResponsesToolNames               ~14 us/op  6.8 KB  122 allocs (120-turn body; reuses the parsed tools members)
#   BenchmarkAnthropicStreamConversionLongText      ~2.9 ms/op ~2.13 MB 5348 allocs (200 KB completion; text not retained)

# End-to-end gateway baseline (assembled server + in-process upstream; metrics, matrix and clock caveats in docs/PERF.md)
go test ./internal/server -run '^$' -bench BenchmarkGatewayEndToEnd -benchmem -benchtime=300ms -count=1

# Local pprof archive (gitignored): docs/PERF.md → artifacts/perf/
# CLI2API_ENGINE is a no-op ModeV2 env: docs/MIGRATION.md
# codec/legacy removed (W22); remaining checklist: docs/v2-delete-checklist.md

# Qoder child runtime
(cd worker && npm ci && npm test)

# Console
(cd frontend && npm ci && npm test && npm run build && npm run lint)
# Browser gate (requires Playwright Chromium; runs after build)
(cd frontend && npx playwright install --with-deps chromium && npm run test:browser)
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

## Linux image acceptance

The container CI job loads the local `linux/amd64` build without pushing it.
The release job checks both platform manifests and tests the same immutable
image index that will be promoted. Both jobs start the bundled server and
updater with a private Unix socket, temporary SQLite data, and no external
network access. The checks cover console assets, restart, legacy migration,
and the transition from maintenance to ready after explicit recovery.

To rehearse with local Linux binaries and Node.js 22.13+ (no Docker required),
run from the repository root with port 3010 free:

```bash
export EXPECTED_VERSION=v0.0.0 EXPECTED_SHA="$(git rev-parse HEAD)"
flags="-X github.com/caigee-cmd/cli2api/internal/buildinfo.Version=$EXPECTED_VERSION -X github.com/caigee-cmd/cli2api/internal/buildinfo.Commit=$EXPECTED_SHA"
CGO_ENABLED=0 go build -ldflags "$flags" -o dist/rehearsal/qoder-api-proxy ./cmd/server
CGO_ENABLED=0 go build -ldflags "$flags" -o dist/rehearsal/cli2api-updater ./cmd/updater
node scripts/check-release-image.mjs dist/rehearsal
```

This checks the binaries, not the container packaging or host rollback. To
check a local Docker image built with matching version and commit arguments,
run `bash scripts/check-release-image.sh "$(docker image inspect --format '{{.Id}}' cli2api:ci)"`.

## Maintainer release

Do not create or push version tags by hand. The tag, GitHub Release, updater assets, and GHCR image aliases all come from one serialized `workflow_dispatch` on `main`.

### Before you run it

1. `main` is the commit you want to ship. The workflow waits for CI on that exact SHA.
2. `changelog/unreleased/` has bilingual fragment files for every user-facing change on `main` since the last published tag. The workflow concatenates those files into the GitHub Release and the console System page. When a fixed-version refresh targets an already archived version, `extract-for-release` keeps that version's archived notes and appends the new fragments, de-duplicating identical bullets. `validate` allows an empty unreleased directory; `extract-for-release` fails if it is empty and the target version heading does not already exist.
3. Do not archive fragments or edit `CHANGELOG.md` yourself before the run. The workflow reads `changelog/unreleased/` first; archive only after the tag is public, through the pull request the workflow opens.
4. Do not ship a change that edits the SQL bytes of an already-applied SQLite migration. Existing databases panic on boot with `checksum mismatch`, and the host updater rolls back. Append a new numbered entry in `internal/store/migrations.go`; the public architecture map is in `docs/ARCHITECTURE_SUMMARY.md`.
5. When a release first requires the external credential envelope, set the repository variable `CLI2API_MIN_COMPATIBLE_VERSION` to that release tag (for example `v0.8.21`) before dispatching the workflow. The release job embeds it as a compatibility floor so the updater refuses rollback to a build that cannot read migrated credentials.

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
