# Deploy with Docker Compose

## 1. Start

Docker Compose runs the application. The supported launchers also provision and
verify the required host updater. Use Docker Engine + Compose on Linux or Docker
Desktop on macOS / Windows (Linux containers).
The `qoder-data` volume stores SQLite and account credentials. Source runs are
for development and do not support managed updates.

From the repository root, use:

macOS / Linux:

```bash
./scripts/start.sh
```

Windows PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\start.ps1
```

Both launchers create `deploy/.env` if needed, pull the published image, fall
back to a local build when necessary, and wait for `/health` (liveness). The
Compose healthcheck uses `/ready` (readiness), which also checks SQLite and
draining state.

To run Compose directly for development or manual operation, create
`deploy/.env` first (an empty file is enough for defaults; do not overwrite an
existing file). This bypasses host-updater provisioning:

```bash
docker compose --env-file deploy/.env -f deploy/docker-compose.yml up -d
```

Add `--build` to build from the checked-out source. Only `127.0.0.1:3010` is
published.

On first start the console key is published once to `/data/admin-key.txt`
(mode 0600) in the data volume and retired automatically after 5 minutes.
It is never written to the container log. Read it during that bootstrap window with:

```bash
docker compose --env-file deploy/.env -f deploy/docker-compose.yml exec qoder-api-proxy cat /data/admin-key.txt
```

Open `http://127.0.0.1:3010`, sign in with that key, and add an account.
After sign-in, rotate the key in **System → Console key** and store the returned
secret in your password manager; no plaintext sidecar is kept after rotation.
Create a separate client key in **API keys** for applications; it only grants
access to `/v1/*` and can be restricted by provider and region.


### External master key

Production startup requires an external 32-byte AES-256-GCM master key; there is
no in-database key fallback. The supported launchers (`scripts/start.sh`,
`scripts/start.ps1`, `deploy/install-updater.sh`, `deploy/install-updater.ps1`)
create a 32-byte key on first run at `CLI2API_MASTER_KEY_HOST_PATH` (default
`~/.cli2api/master.key`) and persist only the path and id in `deploy/.env`.
Back up that file securely: losing it makes stored credentials unrecoverable.

`deploy/docker-compose.yml` mounts the host file read-only at
`/run/secrets/cli2api_master_key` and passes `CLI2API_MASTER_KEY_FILE`,
`CLI2API_MASTER_KEY_ID`, and optional `CLI2API_MASTER_KEY_ROTATION_FILES`
(`<id>=<path>` or `<path>` entries). For Docker Swarm, replace the bind mount
with a Docker secret of the same target name. Never put key bytes in
`deploy/.env`, compose files, container logs, or version control. Direct Compose
runs without `CLI2API_MASTER_KEY_HOST_PATH` fail fast; startup also fails closed
if the key file is missing, invalid, or writable by group/others.

## 2. Add accounts

Use **Accounts** to add an account with its supported login method:

| Provider | Region | Login / import | Status |
|----------|--------|----------------|--------|
| Qoder | Global / CN | Browser OAuth, PAT, `qoder-native-v1` | Stable |
| WorkBuddy | Global / CN | Browser OAuth, `workbuddy-oauth-v1` / `workbuddy-accounts` | Stable |
| Trae | CN | Browser OAuth, `trae-oauth-v1` | Stable |
| Devin | Global | Browser OAuth, `devin-session-v1` | Experimental |
| Command Code | Global | API key, `command-key-v1` | Experimental |
| Codex | Global | Browser OAuth, `codex-oauth-v1` | Experimental |
| Zhipu GLM | CN | API key, `zhipu-key-v1` | Experimental |
| QwenWork | Global / CN | Browser OAuth, `qwenwork-oauth-v1` | Experimental |
| Kimi Code | CN | Browser OAuth, `kimi-oauth-v1` | Experimental |
| CodeArts | CN | Browser OAuth, `codearts-oauth-v1` | Experimental |
| Kiro | US East / EU Central | Browser OAuth, API key, `kiro-oauth-v1` | Experimental |
| Muse (Meta) | Global | Browser OAuth, API key, `meta-oauth-v1` / `meta-key-v1` | Experimental |
| MiniMax Code | Global / CN | Browser OAuth, `minimaxcode-oauth-v1` | Experimental |
| OpenCode | Go / Zen | API key, `opencode-key-v1` | Experimental |
| Custom API | API | Base URL + API key, `custom-api-v1` / `provider-spec-v1` | Experimental |
| FreeMilk | Global | Browser OAuth, `freemilk-oauth-v1` | Experimental |
| DevEco Code | CN | Browser OAuth, `deveco-oauth-v1` | Experimental |

The Status column matches the console's account picker: Qoder, WorkBuddy, and
Trae are the stable logins, and everything else is an experimental adapter that
is not a production promise. The authoritative list is the descriptor registry
in `internal/providers/registry.go`.

Qoder CN, WorkBuddy, and Trae are implemented; live-account acceptance is still
pending. Kimi Code CN and CodeArts have single-account end-to-end acceptance;
CodeArts quota-exhaustion failover is still pending. A PAT-backed Qoder account
runs in-process. A Qoder account that still carries the legacy `qoder-native-v1`
credential keeps one isolated Node worker and HOME until you sign it in again
with a PAT. Every other provider uses a Go in-process adapter. All durable
credentials stay in SQLite.

Check-in is declared per provider and per region. Providers that declare it
today are WorkBuddy CN, QwenWork, Qoder, Trae, MiniMax Code, and CodeArts, and
each offers a manual check-in on the account card. Automatic check-in
is opt-in per account and disabled by default; the default time for each
provider is set under **System → Automatic check-in**, and an account can
override it. WorkBuddy also has a per-account token keepalive, disabled by
default. Enable either only if you want those automatic account operations.

## 3. Connect a client

Use `http://127.0.0.1:3010/v1` on the host. For another container on the same
Docker network:

```text
base_url = http://qoder-api-proxy:3010/v1
api_key  = <client key created in the console>
```

Get a model ID from **Access** or `GET /v1/models`, then test a request:

```bash
export CLI2API_API_KEY='paste-your-client-key'

curl http://127.0.0.1:3010/v1/chat/completions \
  -H "Authorization: Bearer $CLI2API_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "<model-id-from-v1-models>",
    "messages": [{"role": "user", "content": "Reply with OK only"}],
    "stream": false
  }'
```

PowerShell equivalent:

```powershell
$env:CLI2API_API_KEY = "paste-your-client-key"
$Headers = @{ Authorization = "Bearer $env:CLI2API_API_KEY" }
$Body = @{
  model = "<model-id-from-v1-models>"
  messages = @(@{ role = "user"; content = "Reply with OK only" })
  stream = $false
} | ConvertTo-Json -Depth 4
Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:3010/v1/chat/completions" -Headers $Headers -ContentType "application/json" -Body $Body
```

Pin a request to a specific account with the `X-Qoder-Account: acc_...` header
(a historical header name that applies to every provider). Consecutive turns of
the same conversation prefer the same account from the first user message
(including image-only turns);
`X-CLI2API-Session` remains an optional override.
Account pinning is a routing preference, not an authorization boundary: a missing
account can fall back to the pool, and cooling pins may escape within the same
provider and region. Use client-key grants to enforce access limits.

Cross-provider routing for shared model IDs is enabled by default. Use a
provider-prefixed ID such as `qoder/<model-id>` to restrict the provider.
When cross-provider routing is disabled, a provider prefix is required.
Key grants, region constraints, model support, and account readiness still apply.

## 4. Configuration

Most settings are in the console: **System** for the global proxy, **Accounts**
for per-account proxy and concurrency, and **API keys** for client access.
Global and Qoder proxies accept HTTP(S) only; every in-process provider's
account proxy also accepts SOCKS5. Use `direct` or `none` to bypass proxy
inheritance.

The administrator key is generated once and stored in SQLite. Rotate it in the
console; environment variables cannot replace it.

<details>
<summary>Advanced environment variables and diagnostics</summary>

| Variable | Default | Purpose |
|----------|---------|---------|
| `QODER_DATA_DIR` | `/data` | SQLite database and durable account credentials |
| `QODER_RUNTIME_DIR` | `/run/cli2api` | Ephemeral per-account runtime homes for providers that use child processes |
| `QODER_MAX_RETRY_ACCOUNTS` | `4` | Maximum accounts attempted for one request (1–256). Set 0 to try all eligible accounts, up to 256. |
| `CLI2API_MAX_BODY_BYTES` | `67108864` (64 MiB) | Wire request body cap; over-limit returns 413 |
| `CLI2API_MAX_DECOMPRESSED_BODY_BYTES` | same as `CLI2API_MAX_BODY_BYTES` | Decompressed gzip body cap; over-limit returns 413 instead of buffering a zip bomb |
| `CLI2API_SHUTDOWN_TIMEOUT` | `5m` | Graceful drain window for in-flight requests/SSE streams after SIGTERM; keep Compose `stop_grace_period` above `READY_DRAIN_DELAY` + this value |
| `CLI2API_READY_DRAIN_DELAY` | `12s` | After SIGTERM, keep serving with `/ready=503` this long so probes/LBs stop sending traffic before `Shutdown`; set `0` to skip |
| `CLI2API_HTTP_MAX_IDLE_CONNS` | `256` | Shared egress keep-alive idle connection pool total |
| `CLI2API_HTTP_MAX_IDLE_CONNS_PER_HOST` | `64` | Shared egress idle connections per upstream host |
| `CLI2API_HTTP_MAX_CONNS_PER_HOST` | `128` | Active+idle dials per upstream host (`0` = unlimited) |
| `CLI2API_HTTP_IDLE_CONN_TIMEOUT` | `90s` | Idle keep-alive connection expiry |
| `CLI2API_CATALOG_REFRESH_INTERVAL` | `10m` | Background model-catalog refresh interval (Go duration or plain minutes); `0` disables the loop; malformed values fall back to the default |
| `CLI2API_IDLE_SELF_TEST` | `1` | Low-cost synthetic self-test after a long quiet period; each probe is one non-streaming token with reasoning disabled and never changes cooldowns or request logs |
| `CLI2API_IDLE_SELF_TEST_IDLE_AFTER` | `30m` | Quiet period with no inference request before an idle self-test may run |
| `CLI2API_IDLE_SELF_TEST_INTERVAL` | `1h` | Minimum spacing between idle probes |
| `CLI2API_IDLE_SELF_TEST_DAILY_MAX` | `24` | Maximum idle probes per UTC day; `0` disables them |
| `CLI2API_IDLE_SELF_TEST_ALLOW_PAID` | `0` | Also probe paid models after confirmed free models are exhausted; keep off unless the tiny spend is acceptable |
| `CLI2API_LOG_RETENTION_DAYS` | `7` | Days a request log keeps detail rows (attempts and usage details); older rows keep aggregate totals only |
| `CLI2API_LOG_MAX_ROWS` | `20000` | Maximum request-log rows that still carry detail, independent of age |
| `CLI2API_LOG_TOTALS_RETENTION_DAYS` | `730` | Days aggregate-only request-log rows survive after detail is cleared; never shorter than `CLI2API_LOG_RETENTION_DAYS` |
| `CLI2API_CREDIT_FLOOR` | `0` | Global default remaining-credit floor for paid-model routing; `0` disables it; per-account/provider overrides win |
| `CLI2API_PERCENT_FLOOR` | `0` | Global default remaining-percent floor for percent-quota routing; `0` disables it; per-account/provider overrides win |
| `TZ` | `Asia/Shanghai` | Container/log timezone |
| `CLI2API_IMAGE_FETCH_ALLOW_PRIVATE` | unset | Client-supplied remote image URLs (CodeArts inlining) normally must resolve to public addresses only; set `1` to also allow LAN/loopback attachment hosts |
| `CLI2API_USAGE_FETCH_ALLOW_PRIVATE` | unset | Custom usage-script HTTPS URLs normally must resolve to public addresses (loopback always allowed); set `1` to also allow LAN/RFC1918 billing endpoints |
| `SSL_CERT_FILE` | unset | Standard Go custom root CA bundle for an internal/self-signed upstream; use instead of disabling TLS verification |
| `QODER_SSE_DIAGNOSTIC_MODELS` | empty | Comma-separated Qoder model IDs for redacted SSE diagnostics in Runtime Logs; `*` enables all |
| `QODER_WORKER_BASE_PORT` | `32100` | Internal child-runtime port range |
| `CLI2API_STREAM_TTFB_MS` | `90000` | Shared stream first-byte deadline in ms (response head + first meaningful SSE event), every provider; min `5000`; timeout fails over to the next account |
| `CLI2API_STREAM_IDLE_MS` | `90000` | Shared stream idle deadline in ms (resets on every read, including collected forced-SSE non-stream bodies); min `10000`; stalls fail over without cooling the account |
| `CLI2API_NONSTREAM_TIMEOUT_MS` | `900000` | Total deadline for one buffered non-stream attempt in ms; min `30000` |
| `QODER_STREAM_TTFB_MS` | `90000` | Legacy Qoder override for the stream first-byte deadline in ms; Go side and worker; min `5000`; falls back to `CLI2API_STREAM_TTFB_MS` |
| `QODER_STREAM_TOTAL_MS` | `300000` | Qoder worker mid-stream stall timeout in ms: aborts only after this long with no new chunk (resets per chunk, not a wall-clock cap); never below the TTFB value |
| `CLI2API_STREAM_HEARTBEAT_AFTER_MS` | `20000` | SSE early-commit delay before `: keepalive` comment frames start while waiting for the upstream head; min `1000` |
| `CLI2API_STREAM_HEARTBEAT_INTERVAL_MS` | `10000` | Keepalive frame interval once SSE headers are committed; min `1000` |
| `CLI2API_WORKBUDDY_CACHE_RETENTION` | unset | Default `cache_retention` value (for example `long`) for WorkBuddy requests that omit it; an explicit client value wins; the Anthropic-inbound bridge fills `long` only when neither is set |
| `CLI2API_TRAE_CACHE_ENRICH` | `1` | Trae CN backfills missing or zero SSE cache tokens from the session billing API after the response ends (bounded under 1s, fail-closed); set `0`/`false`/`off` to disable |
| `CLI2API_TRAE_CACHE_ENRICH_DEBUG` | `0` | When `1`/`true`, logs up to 50 bounded Trae cache-enrichment skip diagnostics per process (no credentials/response bodies; session ids masked) |
| `QODER_SIGNATURE_SECRET` | built-in | Override the COSY request-signing secret for in-process Qoder; leave unset unless upstream rotates it |
| `QODER_PROXY_URL` | empty | Initial global outbound proxy: `http(s)://`, `direct`, or `none`; saved console settings take precedence |
| `QODERCLI_JS` | `/opt/qodercli.js` | Pinned Qoder Global CLI bundle (image copies JS only; no npm package tree) |
| `QODERCNCLI_JS` | `/opt/qoderclicn.js` | Pinned Qoder CN CLI bundle |
| `UPDATE_GITHUB_TOKEN` | empty | Optional GitHub token for release checks |
| `UPDATE_AGENT_URL` | empty | Docker Desktop host updater URL, written by the installer |
| `UPDATE_AGENT_TOKEN` | empty | Docker Desktop updater token, written by the installer |
| `CLI2API_UPDATER_SOCKET_DIR` | platform-specific | Host directory mounted read-only for the Linux updater socket |
| `CLI2API_HOST_BIND` | `127.0.0.1` | Host interface for the published port; keep loopback unless a firewall/reverse proxy requires otherwise |
| `CLI2API_UPDATE_SOURCE` | `upstream` | Initial managed update source: `upstream` or `fork`; the console selector persists later changes in the host updater |
| `CLI2API_IMAGE_REPOSITORY` | unset | Optional downstream image mirror override for the host updater |
| `CLI2API_GITHUB_REPOSITORY` | unset | Optional downstream release mirror override for the host updater |

These are process settings; Compose passes only variables declared in its
`environment` section. For variables not listed there, add them through a local
`deploy/docker-compose.override.yml` and include that file with `-f` when running
Compose directly. An entry in `deploy/.env` alone is not enough.

Provider client-version pins can be overridden without a rebuild with
`CLI2API_WORKBUDDY_CN_VERSION`, `CLI2API_WORKBUDDY_GLOBAL_VERSION`,
`CLI2API_KIMI_VERSION`, `CLI2API_OPENCODE_VERSION`, `CLI2API_TRAE_VERSION` /
`CLI2API_TRAE_CODE`, `CLI2API_QWENWORK_CN_VERSION` /
`CLI2API_QWENWORK_CN_CODE`, and `CLI2API_QWENWORK_GLOBAL_VERSION` /
`CLI2API_QWENWORK_GLOBAL_CODE`; an explicit value wins over versionfeed
discovery. These feed catalog client identity (and QwenWork's UA, signature
payload, and version headers). `OPENCODE_USER_AGENT_VERSION` overrides the
OpenCode User-Agent (chat and catalog), and `CMD_CLI_VERSION` overrides Command
Code's CLI version header.

For Qoder stream diagnostics, set `QODER_SSE_DIAGNOSTIC_MODELS` to a model ID
from `/v1/models` and recreate the container. Diagnostics record event metadata,
not prompts, responses, tool arguments, or credentials.

</details>

## 5. Endpoints and limits

| Method | Path | Purpose |
|--------|------|---------|
| `GET` | `/health` | Liveness probe: process alive; no API key required |
| `GET` | `/ready` | Readiness probe: SQLite reachable and not draining (503 otherwise); no API key required |
| `GET` | `/v1/models` | Model catalog |
| `POST` | `/v1/chat/completions` | OpenAI-compatible chat |
| `POST` | `/v1/messages` | Anthropic-compatible messages |
| `POST` | `/v1/responses` | OpenAI Responses-compatible API |
| `GET/POST/PATCH/DELETE` | `/api/*` | Console management API |

Console `/api/*` requires the administrator key. `/v1/*` accepts that key or an
enabled client key. `/health`, `/ready`, static frontend resources, and `/v1/*` CORS
preflight `OPTIONS` do not require authentication.

Every gateway response carries `X-Trace-Id`. A caller's valid W3C
`traceparent` is joined; otherwise a new trace id is generated. Structured
request logs record `request_id`, latency, TTFB, attempt count, provider/account,
and error kind; outbound provider calls receive a child `traceparent`.
Gateway-originated errors (auth, body limit, routing, maintenance) return
`X-CLI2API-Error-Source: gateway`; upstream provider errors return
`X-CLI2API-Error-Source: upstream` alongside `X-Qoder-Error-Kind` and
`X-Qoder-Failover`.

Graceful shutdown: on SIGTERM the process flips `/ready` to 503, stops
accepting connections, and drains in-flight requests for
`CLI2API_SHUTDOWN_TIMEOUT` (default 5 minutes). Compose sets
`stop_grace_period: 5m30s` so Docker does not SIGKILL long SSE streams first.

### Streaming through Nginx

See [`nginx.conf.example`](nginx.conf.example) for a copy-ready location block
that disables buffering, gzip, and proxy caching for SSE, keeps HTTP/1.1
chunked transfer, and extends read timeouts. Verify with
`curl -N --http1.1` and compare `time_starttransfer` against `time_total` with
and without the proxy. `X-Accel-Buffering: no` only covers the nginx layer; an
outer CDN/load balancer must also disable response buffering.

Messages / Responses are compatibility APIs, not full official API
implementations. Responses supports bounded, encrypted server-side response
state for `previous_response_id` and `store`; Messages keeps no server-side
conversation state. Neither executes upstream-specific tools. Image input follows the upstream model catalog:
WorkBuddy's `supportsImages` models (DeepSeek V4 / V4.1, GLM, Kimi, and
others), Qoder's vision models, QwenWork `is_vl` models, Kimi Code models that
declare image input, Trae's measured vision-capable models, experimental Devin
base64 data URLs, and Codex image modalities all pass through, and each model's
declared capability is exposed as `supports_images` on `/v1/models` and
`/api/models`. Zhipu does not declare image input.

## 6. Managed updates

Managed updates are provisioned by the supported deployment launchers; the
host updater is required, not an optional feature. `scripts/start.sh` and
`scripts/start.ps1` start the application, install the platform updater when
needed, recreate the application once to load its updater connection, and
verify that the running container can reach it. Re-running a launcher leaves a
matching healthy updater alone, but refreshes a reachable daemon whose installed
binary no longer matches the running application image.

Managed updates default to the canonical `caigee-cmd/cli2api` release and
GHCR image. Set `CLI2API_UPDATE_SOURCE=fork` in `deploy/.env` to use the
personal `guyu233/cli2api` release instead; `CLI2API_IMAGE_REPOSITORY` and
`CLI2API_GITHUB_REPOSITORY` remain available as explicit mirror overrides.
The same two trusted sources are available from **System → Updates** in the
console. The selector updates the host updater configuration; it does not
silently downgrade a running version when the selected source has an older
release.

On Linux, deployment installs a systemd service and therefore requires root
privileges once (the shell launcher uses `sudo` when needed). macOS installs a
per-user LaunchAgent; Windows installs a per-user Scheduled Task. The Windows
launcher must run as the Docker Desktop user, and Docker Desktop must use Linux
containers.

Direct `docker compose up` is a development/manual path and does not provision
host services. For a managed production deployment, use the platform launcher
above; do not skip updater installation.

| Host | Container platform | Updater asset |
|------|--------------------|---------------|
| Linux x86-64 | `linux/amd64` | `cli2api-updater_linux_amd64` |
| Linux ARM64 | `linux/arm64` | `cli2api-updater_linux_arm64` |
| macOS Intel | Docker Desktop `linux/amd64` | `cli2api-updater_darwin_amd64` |
| macOS Apple Silicon | Docker Desktop `linux/arm64` | `cli2api-updater_darwin_arm64` |
| Windows x86-64 | Docker Desktop Linux containers | `cli2api-updater_windows_amd64.exe` |
| Windows ARM64 | Docker Desktop Linux containers | `cli2api-updater_windows_arm64.exe` |

Installers prefer checksum-verified release binaries and fall back to the
running container's binary or a local Go build when needed. Asset downloads are
resumable, retry transient failures, and pin the resolved SHA-256 digest in the
persisted updater job so a retry cannot switch artifacts mid-flight.

Before installing or starting the updater, run the production preflight:

```bash
/usr/local/bin/cli2api-updater --preflight \
  --compose-file /path/to/deploy/docker-compose.yml \
  --env-file /path/to/deploy/.env \
  --container qoder-api-proxy \
  --listen 127.0.0.1:3011
```

The preflight fails closed when the application bind is not loopback-only, the
updater TCP listener is not loopback-only, a compose port is published on a
wildcard interface, backup retention is outside `1..20`, external master key
provisioning is absent, Linux SSH permits root password login, a host reboot
is pending, or the target container publishes a wildcard port. On macOS and
Windows the installers pass the same loopback `--listen 127.0.0.1:3011` to
preflight that the background service uses. Host patch application is never claimed from metadata mtime alone: unknown state is
reported as `unverified/unsafe` for operator verification.
Production Compose pins `127.0.0.1:3010:3010`; use a local reverse proxy instead
of exposing the console directly. `CLI2API_BACKUP_RETENTION` defaults to `3`.

The application container never receives the Docker socket. Linux uses a private
Unix Socket. macOS runs a per-user LaunchAgent and Windows runs a current-user
Scheduled Task; both Docker Desktop platforms use an authenticated updater bound
to `127.0.0.1` and reached through `host.docker.internal`.

In **System**, download the latest stable update, then confirm installation.
Preparation and apply keep business traffic blocked through image download,
SQLite backup verification, container recreation, readiness checks, and any
rollback. Confirmation creates a SQLite snapshot, verifies `quick_check`,
foreign keys, readability, and SHA-256, then replaces the container. Active
connections may be interrupted; clients should retry. Development builds
without a semantic version cannot use managed updates.

Fixed-version releases are supported. The updater compares the running build
commit with the release's commit, so a rebuilt `v0.8.19` can be offered even
though the displayed version stays unchanged. Apply verifies that the recreated
container uses the prepared target image and records the service instance ID,
artifact digest, backup path/hash, and fencing token in the persistent job
status. The old image stays under a separate rollback tag until the readiness
check succeeds. After recreation, the host updater checks `/ready` and the
expected version, including SQLite availability and maintenance state. Older
installed launchers that pass `--health-url .../health` are normalized to the
matching `/ready` endpoint.

Updates jump directly to the latest stable release. The console shows skipped
versions and offers rollback to one of the three previous stable releases.
If an upgrade fails its health check or updater replacement, the updater restores
the previous image, pre-update SQLite snapshot, and host updater binary, then
re-verifies the version, readiness, restored SQLite `quick_check`/hash, and the
`/data` mount identity. `CLI2API_BACKUP_RETENTION` controls how many official
snapshots are retained in `/data/backups` (deploy cutover dumps are pruned).
The newest snapshot and the encrypted migration snapshot referenced by the
live database are both required. With retention set to `1`, both files are
kept. Preserve the migration snapshot alongside the database and keep the
external master key separately. Startup checks the recorded snapshot at its
original path and refuses missing or altered evidence.

When the updater reports `unknown`, `interrupted`, or a rollback failure, use an
authenticated operator recovery request against the host endpoint (Unix socket
or loopback TCP with the updater bearer token):

```bash
curl --unix-socket /run/cli2api-updater/updater.sock \
  -H 'Content-Type: application/json' \
  -d '{"action":"retry_rollback"}' \
  http://localhost/v1/recover
```

`retry_rollback` restores the persisted previous image/database/updater binary.
For an untrusted state that cannot be rolled back, an operator may explicitly
send `{"action":"mark_failed","confirm":true}` after manual recovery. Recovery
operations are authenticated and refuse to guess a terminal state.

After the credential-encryption migration, a release may declare a minimum
compatible version with `<!-- cli2api-min-compatible-version: vX.Y.Z -->` in
its release body. The updater persists that floor and rejects rollback targets
below it instead of starting an incompatible old binary.

The fixed-version upgrade flow was live-verified on Linux against the
production-style host updater, including backup creation, container replacement,
and post-update health checks. Linux automatic rollback was exercised in
production: a readiness-interlock fault during the 2026-12-23 refresh triggered
the rollback path, the service recovered to healthy, and the same-version fix
then passed a production managed refresh. macOS and Windows host acceptance
remain unrehearsed; the updater fault-injection matrix covers simulated Linux,
macOS, and Windows runner paths, crash recovery, corrupt status, digest
mismatch, download timeout/resume, and rollback failure/recovery. Release
pipelines validate both platform manifests and run the Linux/amd64 image
by digest before promoting the same build. Pull requests run the same offline
checks on a local image: fresh installation, console delivery, persistent
restart, and migration of a legacy SQLite fixture. Corrupt updater status must
keep `/ready` at HTTP 503 until explicit recovery restores HTTP 200. This
checks the bundled processes, not a full host upgrade or rollback. Keep a
separate database backup before upgrading.

Keep `deploy/.env` private: Docker Desktop mode stores an updater token there.
Do not remove `qoder-data` or run `docker compose down -v` unless you intend to
delete the accounts and credentials.


## Cache affinity and message rectification

These switches follow the reference 2api gateways and are off by default except
the Anthropic thinking rectifier, which is on because OpenAI-compatible
upstreams do not validate Anthropic thinking signatures.

| Variable | Default | Description |
|---|---|---|
| `CLI2API_MSGSTAT_SHARDS` | `0` | When a request has no conversation id and no content seed, bound it to N account buckets per (API key, model, system prefix, tools). A chat that already has a user message keeps its content-seed affinity. Mirrors `WB_MSGSTAT_SHARDS`; `0` disables the fallback. |
| `CLI2API_AFFINITY_DEBUG` | `0` | Log the session-affinity source at prepare time, and prompt/cache-token diagnostics when the request finishes, on `/v1/chat/completions`, `/v1/messages`, and `/v1/responses`. |
| `CLI2API_THINKING_RECTIFIER` | `on` | Set `off` to replay historical Anthropic thinking blocks unchanged. |
| `X-CLI2API-Session` / `X-Conversation-Id` / `X-Session-Id` / `X-Thread-Id` | — | Explicit conversation id. Body `conversation_id` / `conversationId` / `session_id` / `metadata.*` aliases are also recognised so client turns stay on one account and keep the upstream prompt cache warm. |
