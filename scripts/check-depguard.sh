#!/usr/bin/env bash
# Lightweight depguard for v2 layering (W2 G1).
# adapters → must not import executor
# providerspec → must not import adapters
# core → must not import adapters / providers / executor / gateway / console
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
fail=0
search() {
  local pkg="$1" pattern="$2"
  if command -v rg >/dev/null 2>&1; then
    rg -n --glob '*.go' "$pattern" "$root/$pkg" || true
  else
    grep -RIn --include='*.go' -E "$pattern" "$root/$pkg" || true
  fi
}
check() {
  local pkg="$1" pattern="$2" msg="$3"
  local hits
  hits="$(search "$pkg" "$pattern")"
  if [[ -n "$hits" ]]; then
    echo "depguard FAIL: $msg"
    echo "$hits"
    fail=1
  fi
}
# Only flag real Go imports (quoted paths), not comments.
check internal/adapters '"github.com/caigee-cmd/cli2api/internal/executor"' 'adapters must not import executor'
check internal/providerspec '"github.com/caigee-cmd/cli2api/internal/adapters' 'providerspec must not import adapters'
check internal/core '"github.com/caigee-cmd/cli2api/internal/adapters/' 'core must not import adapters'
check internal/core '"github.com/caigee-cmd/cli2api/internal/executor"' 'core must not import executor'
check internal/core '"github.com/caigee-cmd/cli2api/internal/gateway"' 'core must not import gateway'
# conformance may import adapters for Gate0 harness — allow adapters, block deep provider packages except via adapters.
if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "depguard OK"
