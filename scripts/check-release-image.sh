#!/usr/bin/env bash
# Run the local CI image ID or the exact multi-platform release digest. No
# published ports, host data, Docker socket or registry credentials are mounted.
set -euo pipefail
: "${EXPECTED_VERSION:?}" "${EXPECTED_SHA:?}"
image="${1:?expected image ID or digest}"
[[ "$image" =~ (^|@)sha256:[0-9a-f]{64}$ ]] || { echo 'Expected immutable image reference' >&2; exit 1; }
docker run --rm -i --platform linux/amd64 --pull never --network none \
  -e EXPECTED_VERSION -e EXPECTED_SHA "$image" node --input-type=module - \
  < "$(dirname "$0")/check-release-image.mjs"
