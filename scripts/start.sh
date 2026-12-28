#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${ROOT_DIR}/deploy/.env"
COMPOSE=(docker compose --env-file "${ENV_FILE}" -f "${ROOT_DIR}/deploy/docker-compose.yml")

if [[ ! -f "${ENV_FILE}" ]]; then
  cp "${ROOT_DIR}/deploy/.env.example" "${ENV_FILE}"
  echo "Created ${ENV_FILE}; the launcher will provision an external master key on first startup."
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

ensure_master_key() {
  local key_path key_id key_file
  key_path="$(read_env_value CLI2API_MASTER_KEY_HOST_PATH)"
  key_path="${CLI2API_MASTER_KEY_HOST_PATH:-${key_path}}"
  if [[ -z "${key_path}" ]]; then
    key_path="${QODER_DATA_DIR:-${HOME}/.cli2api}/master.key"
  fi
  key_id="$(read_env_value CLI2API_MASTER_KEY_ID)"
  key_id="${CLI2API_MASTER_KEY_ID:-${key_id:-active}}"
  if [[ ! -f "${key_path}" ]]; then
    mkdir -p "$(dirname "${key_path}")"
    chmod 0700 "$(dirname "${key_path}")"
    if command -v openssl >/dev/null 2>&1; then
      (umask 077 && openssl rand -hex 32 > "${key_path}")
    else
      (umask 077 && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' > "${key_path}")
    fi
    echo "Created a new 32-byte master key at ${key_path}. Back it up securely; losing it makes stored credentials unrecoverable."
  fi
  key_file="$(read_env_value CLI2API_MASTER_KEY_FILE)"
  if [[ -z "${CLI2API_MASTER_KEY_FILE:-}" && -z "${key_file}" ]]; then
    set_env_value CLI2API_MASTER_KEY_FILE /run/secrets/cli2api_master_key
    key_file=/run/secrets/cli2api_master_key
  fi
  if [[ -z "${key_id}" ]]; then
    echo "CLI2API_MASTER_KEY_ID is required." >&2
    exit 1
  fi
  if [[ -z "${key_file}" ]]; then
    echo "CLI2API_MASTER_KEY_FILE is required." >&2
    exit 1
  fi
  export CLI2API_MASTER_KEY_HOST_PATH="${key_path}"
  export CLI2API_MASTER_KEY_ID="${key_id}"
  if [[ -n "${CLI2API_MASTER_KEY_ROTATION_FILES:-}" ]]; then
    export CLI2API_MASTER_KEY_ROTATION_FILES
  elif [[ -n "$(read_env_value CLI2API_MASTER_KEY_ROTATION_FILES)" ]]; then
    export CLI2API_MASTER_KEY_ROTATION_FILES="$(read_env_value CLI2API_MASTER_KEY_ROTATION_FILES)"
  fi
}

set_env_value() {
  local key="$1" value="$2" temp_file
  temp_file="$(mktemp "${ENV_FILE}.XXXXXX")"
  awk -v key="${key}" -v value="${value}" '
    BEGIN { found = 0 }
    index($0, key "=") == 1 { if (!found) print key "=" value; found = 1; next }
    { print }
    END { if (!found) print key "=" value }
  ' "${ENV_FILE}" > "${temp_file}"
  chmod 0600 "${temp_file}"
  mv "${temp_file}" "${ENV_FILE}"
}

apply_initial_image_source
ensure_master_key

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