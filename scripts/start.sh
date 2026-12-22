#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${ROOT_DIR}/deploy/.env"
COMPOSE=(docker compose --env-file "${ENV_FILE}" -f "${ROOT_DIR}/deploy/docker-compose.yml")

if [[ ! -f "${ENV_FILE}" ]]; then
  cp "${ROOT_DIR}/deploy/.env.example" "${ENV_FILE}"
  echo "Created ${ENV_FILE}; SQLite will generate the API key on first startup."
fi

read_env_value() {
  local key="$1"
  awk -v key="${key}" 'index($0, key "=") == 1 { print substr($0, length(key) + 2); exit }' "${ENV_FILE}"
}

apply_initial_image_source() {
  local source image
  if [[ -n "${CLI2API_IMAGE:-}" ]]; then
    return
  fi
  image="$(read_env_value CLI2API_IMAGE)"
  if [[ -n "${image}" ]]; then
    export CLI2API_IMAGE="${image}"
    return
  fi
  source="${CLI2API_UPDATE_SOURCE:-$(read_env_value CLI2API_UPDATE_SOURCE)}"
  case "${source:-upstream}" in
    upstream) export CLI2API_IMAGE="ghcr.io/caigee-cmd/cli2api:latest" ;;
    fork|guyu) export CLI2API_IMAGE="ghcr.io/guyu233/cli2api:latest" ;;
    *) echo "CLI2API_UPDATE_SOURCE must be upstream or fork, got '${source}'." >&2; exit 1 ;;
  esac
}

apply_initial_image_source

started_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
if ! "${COMPOSE[@]}" pull; then
  echo "Published image unavailable; building the image locally."
  "${COMPOSE[@]}" up -d --build
else
  "${COMPOSE[@]}" up -d
fi

for _ in {1..60}; do
  if curl -fsS http://127.0.0.1:3010/health >/dev/null 2>&1; then
    break
  fi
  sleep 1
done

if ! curl -fsS http://127.0.0.1:3010/health >/dev/null 2>&1; then
  "${COMPOSE[@]}" ps
  "${COMPOSE[@]}" logs --no-color --tail=100 qoder-api-proxy
  exit 1
fi

case "$(uname -s)" in
  Linux)
    if [[ "${EUID}" -eq 0 ]]; then
      "${ROOT_DIR}/deploy/install-updater.sh"
    elif command -v sudo >/dev/null 2>&1; then
      sudo "${ROOT_DIR}/deploy/install-updater.sh"
    else
      echo "Managed updates require the host updater. Run this launcher as root or install sudo." >&2
      exit 1
    fi
    ;;
  Darwin)
    if [[ "${EUID}" -eq 0 ]]; then
      echo "Run this launcher as your normal macOS user, not with sudo." >&2
      exit 1
    fi
    "${ROOT_DIR}/deploy/install-updater.sh"
    ;;
  *)
    echo "Unsupported deployment host: $(uname -s). Use scripts/start.ps1 on Windows." >&2
    exit 1
    ;;
esac

echo "CLI2API is running at http://127.0.0.1:3010"
new_key="$("${COMPOSE[@]}" logs --no-color --since "${started_at}" qoder-api-proxy 2>/dev/null | grep -F 'initialized API key' || true)"
if [[ -n "${new_key}" ]]; then
  printf '%s\n' "${new_key}"
else
  echo "The API key is already stored in the SQLite database."
fi
