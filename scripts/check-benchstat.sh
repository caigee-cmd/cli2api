#!/usr/bin/env bash
set -euo pipefail

# Compare against the PR base, push parent, local main, or explicit $BENCH_BASE.
# and fail when a benchmark regresses significantly by more than 10%.
# Works on shallow PR checkouts and when no local main ref exists.
first_parent_base() {
  local parent_sha
  parent_sha="$(git rev-parse --verify --quiet 'HEAD^' 2>/dev/null || true)"
  if [ -z "$parent_sha" ]; then
    echo "benchstat: HEAD has no first parent baseline" >&2
    exit 1
  fi
  printf '%s\n' "$parent_sha"
}

resolve_base() {
  if [ -n "${BENCH_BASE:-}" ]; then
    printf '%s\n' "$BENCH_BASE"
    return
  fi
  if [ "${GITHUB_EVENT_NAME:-}" = "pull_request" ] && [ -n "${GITHUB_BASE_REF:-}" ]; then
    printf 'origin/%s\n' "$GITHUB_BASE_REF"
    return
  fi
  if [ "${GITHUB_EVENT_NAME:-}" = "push" ]; then
    first_parent_base
    return
  fi
  if git rev-parse --verify --quiet origin/main >/dev/null; then
    if [ "$(git rev-parse --verify 'origin/main^{commit}')" = "$(git rev-parse --verify 'HEAD^{commit}')" ]; then
      first_parent_base
      return
    fi
    printf 'origin/main\n'
    return
  fi
  if git rev-parse --verify --quiet main >/dev/null; then
    if [ "$(git rev-parse --verify 'main^{commit}')" = "$(git rev-parse --verify 'HEAD^{commit}')" ]; then
      first_parent_base
      return
    fi
    printf 'main\n'
    return
  fi
  echo "benchstat: no baseline ref found; set BENCH_BASE to a valid commit SHA" >&2
  exit 1
}

base="$(resolve_base)"
base_sha="$(git rev-parse --verify "${base}^{commit}" 2>/dev/null || true)"
if [ -z "$base_sha" ]; then
  fetch_branch="${GITHUB_BASE_REF:-main}"
  git fetch --no-tags --depth=1 origin "+refs/heads/${fetch_branch}:refs/remotes/origin/${fetch_branch}" >/dev/null 2>&1 || true
  base="origin/${fetch_branch}"
  base_sha="$(git rev-parse --verify "${base}^{commit}" 2>/dev/null || true)"
fi
if [ -z "$base_sha" ]; then
  echo "benchstat: baseline ${base} is unavailable; set BENCH_BASE to a valid commit SHA" >&2
  exit 1
fi
head_sha="$(git rev-parse --verify 'HEAD^{commit}')"
echo "benchstat: comparing ${base_sha} against ${head_sha}"

work="$(mktemp -d)"
cleanup() {
  if [[ -d "$work/baseline" ]]; then
    git worktree remove --force "$work/baseline" >/dev/null 2>&1 || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT

if ! git show "${base_sha}:scripts/bench-hot-paths.txt" > "$work/hot-paths.txt" 2>/dev/null; then
  cp scripts/bench-hot-paths.txt "$work/hot-paths.txt"
fi
benchstat_bin="$(command -v benchstat || true)"
if [ -z "$benchstat_bin" ]; then
  go install golang.org/x/perf/cmd/benchstat@v0.0.0-20261209194708-331cfee220ce
  benchstat_bin="$(go env GOPATH)/bin/benchstat"
fi

mapfile -t packages < <(awk 'NF && $1 !~ /^#/ {print $1}' "$work/hot-paths.txt" | sort -u)

extract_regressions() {
  awk -F, '
    $1 == "" && $2 != "" {
      metric = $2
      next
    }
    (metric == "sec/op" || metric == "B/op" || metric == "allocs/op") &&
      $1 != "" && $1 != "geomean" && $6 ~ /^\+[0-9]+([.][0-9]+)?%$/ {
      value = substr($6, 2, length($6) - 2) + 0
      if (value > 10.0) {
        print $1 " [" metric "]"
      }
    }
  ' "$1"
}

run_baseline_bench() {
  local pkg="$1" out="$2"
  (
    cd "$work/baseline"
    GOGC=off go test -run '^$' -bench . -benchmem -benchtime 200ms -count 6 "$pkg" > "$out"
  )
}

run_candidate_bench() {
  local pkg="$1" out="$2"
  GOGC=off go test -run '^$' -bench . -benchmem -benchtime 200ms -count 6 "$pkg" > "$out"
}

# A full git worktree keeps the baseline source independent of uncommitted
# work. Each package's baseline and candidate run back-to-back to reduce host
# frequency drift. GC is disabled because benchmark test binaries can differ
# substantially in unrelated test-only heap size; allocation volume is still
# guarded by the B/op and allocs/op comparisons below.
git worktree add --detach "$work/baseline" "$base_sha" >/dev/null

# Use benchstat's statistically significant A/B result. Higher-is-better
# throughput rows (B/s) are ignored. A possible >10% regression is re-run in
# reverse order and only fails when the same benchmark and metric confirm.
regression_found=0
for pkg in "${packages[@]}"; do
  if [[ ! -d "$work/baseline/$pkg" ]]; then
    echo "benchstat: skipping ${pkg}; package is absent from baseline ${base_sha}" >&2
    continue
  fi
  if [[ ! -d "$pkg" ]]; then
    echo "benchstat: skipping ${pkg}; package is absent from candidate HEAD" >&2
    continue
  fi
  safe="${pkg//\//_}"
  run_baseline_bench "$pkg" "$work/base-${safe}.txt"
  run_candidate_bench "$pkg" "$work/cand-${safe}.txt"
  "$benchstat_bin" -format csv "$work/base-${safe}.txt" "$work/cand-${safe}.txt" > "$work/diff-${safe}.txt"
  cat "$work/diff-${safe}.txt"

  first="$(extract_regressions "$work/diff-${safe}.txt")"
  [[ -n "$first" ]] || continue
  echo "benchstat: confirming possible regression in ${pkg} with reversed run order" >&2
  run_candidate_bench "$pkg" "$work/cand2-${safe}.txt"
  run_baseline_bench "$pkg" "$work/base2-${safe}.txt"
  "$benchstat_bin" -format csv "$work/base2-${safe}.txt" "$work/cand2-${safe}.txt" > "$work/diff2-${safe}.txt"
  cat "$work/diff2-${safe}.txt"
  second="$(extract_regressions "$work/diff2-${safe}.txt")"
  while IFS= read -r key; do
    [[ -n "$key" ]] || continue
    if printf '%s\n' "$second" | grep -Fxq "$key"; then
      echo "${pkg}: ${key}" >> "$work/confirmed.txt"
      regression_found=1
    fi
  done <<< "$first"
done

if [[ "$regression_found" -ne 0 ]]; then
  echo "benchstat: confirmed hot-path regression >10%:" >&2
  cat "$work/confirmed.txt" >&2
  exit 1
fi
echo "benchstat: no hot-path regression >10%"
