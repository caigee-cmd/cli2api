# AGENTS

Go + Node gateway for personal accounts, with OpenAI / Anthropic-compatible endpoints. Stable providers are Qoder, WorkBuddy, and Trae CN Work; every other registered provider is experimental. The provider set is whatever `internal/providers/registry.go` registers, so do not treat any list in these docs as exhaustive.

## Docs

Read this file first. Internal contract and planning docs carry YAML frontmatter
(`id / title / scope / status / read-when / summary / related / last-updated`);
use `read-when` to decide whether to open it.

| File | Read when | What belongs there |
|------|-----------|--------------------|
| `AGENTS.md` | always | Hard rules for agents. Short. |
| `docs/ARCHITECTURE_SUMMARY.md` | quick backend orientation | Public package and runtime map for contributors and AI. |
| `docs/ARCHITECTURE.md` (ignored) | detailed backend, protocol adapters, login, account routing, migrations, console IA, managed update | Local detailed contract; unavailable in a clean checkout. |
| `docs/DESIGN.md` | any console UI work | Public frontend design system: tokens, radii, type, HeroUI picks, copy. |
| `docs/REQUEST.md` (ignored) | detailed routing, failover, cooldown, session affinity, error taxonomy | Local request contract; use code/tests and the architecture summary in a clean checkout. |
| `docs/PLAN.md` (ignored) | milestone work | Local working checklist, not a public product contract. |
| `docs/PROVIDERS.md` (ignored) | adding or designing a provider | Local provider facts and extension notes. |
| `docs/PROVIDERS_TRAE_SOLO.md` (ignored) | Trae CN Work adapter work | Local provider survey and protocol notes. |
| `docs/DEVELOPMENT.md` | build / test / release | Public build, validation, and maintainer release workflow. |
| `changelog/unreleased/README.md` | user-facing PR notes / release notes | Per-PR bilingual fragments. `CHANGELOG.md` is the published archive |
| `docs/REFACTORING.md` | accepted package split | Tracked package-boundary baseline; A–D cleanup is recorded as completed. Do not re-run S00–S15. |
| `docs/HARNESS_BYPASS.md` | vendor CLI/IDE persona vs direct upstream | Live/static matrix: omit product harness prompts while hitting the same cloud ports |
| `docs/audit-report.md` | 需要知道本轮审计确认了哪些缺陷、证据来自哪里 | 审计范围、已修复项、确认但未修复项、基准数据、未覆盖部分 |
| `docs/competitor-research.md` | 需要判断“自研还是复用”成熟方案 | 已核验项目的实际能力、可借鉴点、明确不适用的设计、每个结论的核查深度 |
| `docs/ARCHITECTURE_TARGET.md` | 要做协议解析合并、安全入口、调度扩展等结构性改动 | 现状分层核对 + 目标边界；不替代 `ARCHITECTURE_SUMMARY.md` |
| `docs/refactoring-plan.md` | 决定下一批改动顺序 | 按证据排序的改造清单（根因、方案、风险、验证、完成标准）与状态 |
| `docs/capture-notes.md` (ignored) | protocol facts | Local redacted protocol facts |
| `docs/PRIVATE_DEPLOYMENT.md` (ignored) | host ops | Host ops runbook |

Public AI-facing docs are:

- `AGENTS.md` and `CONTRIBUTING.md` for hard rules and contribution workflow.
- `docs/ARCHITECTURE_SUMMARY.md` for the backend package and runtime map.
- `docs/DESIGN.md` for console UI work.
- `docs/DEVELOPMENT.md` for validation and release workflow.
- `docs/REFACTORING.md` for the accepted package-boundary record.
- `docs/HARNESS_BYPASS.md` when checking whether outbound bodies re-inject product CLI/IDE personas.
- `docs/audit-report.md`, `docs/competitor-research.md`, `docs/ARCHITECTURE_TARGET.md`, and `docs/refactoring-plan.md` for the current audit conclusion, the verified competitor facts, the target boundaries, and the ordered follow-up list.

`docs/ARCHITECTURE.md`, `docs/REQUEST.md`, `docs/PLAN.md`, `docs/PROVIDERS*.md`, `docs/capture-notes.md`, and `docs/PRIVATE_DEPLOYMENT.md` are local-only details. They may not exist in a clean checkout and must not be assumed to be available. Do not add new `TODO.md`, `NOTES.md`, or extra plan files.
`docs/PROVIDERS_TRAE.md` is superseded; do not implement from it. User-facing
install stays in `README.md` (Chinese) / `README_EN.md` (English).
For a clean checkout, start with `AGENTS.md`, then use `docs/ARCHITECTURE_SUMMARY.md` for backend orientation, `docs/DESIGN.md` for UI work, and `docs/DEVELOPMENT.md` for validation and release. Use `docs/REFACTORING.md` as the package-boundary baseline;
verify behavior against current code, and keep implementation, local tests,
live-account acceptance, and release status separate.

## Do

- Pull latest `main` and merge it into the current branch before starting any feature work (skip only when already on up-to-date `main`)
- After console UI changes, run `cd frontend && npm run sync` so `internal/webui/static` matches `frontend/dist`. Do not commit a stale hashed JS/CSS pair.
- User-facing changes add one bilingual file in `changelog/unreleased/` (`### English` / `### 中文`). Do not put upcoming notes in `CHANGELOG.md` and do not add `## Unreleased` there. Do not freeze or unfreeze changelog sections by hand. Do not reuse a fragment filename until that tag's archive PR has merged.
- When `main` is checked out in another worktree, merge PRs with `gh api` / GitHub; do not `git checkout main` here.
- Keep architecture: auth / endpoint / executor / translate, plus `internal/store` (SQLite), `internal/control` (console facade: accounts, keys, settings, catalog, login, import), `internal/runtime` (Manager lifecycle), `internal/providers/qoder` (Qoder HOME/CLI/worker protocol and Adapter), `internal/gateway` (public protocol HTTP), `internal/console` (operator HTTP), `internal/server` (routes/middleware/webui), and `internal/app` (process assembly). `internal/api` is a test-only compatibility facade (`api.New` → `app.New`); do not add business there. Account entities stay in `accounts`; Pool/Item/RouteQuery/Classify and request Prepare live in `executor`. Display catalog cache lives in `control.Catalog`; catalog aggregation, identity filter, and settings decoration live in `control`, not `app`. Public `/v1/chat/completions`, `/v1/messages`, `/v1/responses`, and `/v1/models` live in `gateway`; console `/api/*` lives in `console`; `internal/server` registers both. Console HTTP decodes and maps errors; persist/apply for system settings and console-key rotation live in `control.System` / `control.KeyRotation`. Update job/maintenance lives in `internal/update.Coordinator`. SQLite lives in `internal/store`; process tables live in runtime. Runtime constructs the one Pool and injects it into executor. PAT-backed Qoder accounts (`qoder-pat-v1`) run login, catalog, quota, check-in, and chat in-process through the qauth Bridge; do not spawn a Node worker for them. Accounts that still carry the legacy `qoder-native-v1` CLI blob keep one child process per HOME until the operator re-logs them with a PAT. The registered Adapter includes a Prober and sends chat through the in-process COSY client.  `cmd/server` constructs `app.New`. `accounts` must not import `runtime` or `executor`. Executor Prepare must not take `*http.Request` or import store. Gateway, console, and server must not import store or runtime Manager. App/server/gateway/console must not import `internal/api`. Provider packages must not receive `http.ResponseWriter` or import executor taxonomy; OAuth loopback HTTP stays in `auth.ServeLoopback`. Adapter error classification and cooldown math live in `executor`; gateway only formats the result.
- Prefer direct HTTP/SSE to Qoder cloud APIs
- Pin qodercli / qoderclicn hooks in `worker/src/compat.mjs`; fail loudly on mismatch. Qoder CN is `provider=qoder` + `region=cn`, not a new family
- Reasoning levels follow CC Switch: a level the client sends is forwarded untouched whenever the model declares it, an undeclared level degrades to the nearest lower declared tier (never upward, never to the model default), a request below the floor lands on the cheapest declared tier, and a reasoning mismatch must never move the request to another provider
- Console UI: React + Tailwind v4 + **HeroUI only** for components
- Follow `docs/DESIGN.md` (taste v1 adapted for this console)
- Keep iterating Qoder login, usage, and account routing. Keep scheduling focused on personal-account routing rather than commercial gateway features
- PAT-backed Qoder accounts do not use a per-HOME Node worker. Legacy `qoder-native-v1` accounts still do; do not share that WASM context across accounts. Qoder chat is an in-process COSY client and must not import the CLI bundle per request or per account. Every non-Qoder provider uses an in-process adapter, not one child process per account
- Schema changes go in a new numbered SQLite migration entry in `internal/store/migrations.go`. Never rewrite shipped SQL

## Don't

- Spawn a full `qodercli` agent per request
- Expose host ports publicly
- Commit raw auth blobs / tokens / host IPs / `docs/PRIVATE_DEPLOYMENT.md`
- Leave console `/api/*` or worker `/admin/*` unauthenticated
- Add billing, Redis slots, multi-tenant API keys, or session-hash-for-profit
- Add a new component library, purple AI chrome, centered generic login cards, or emoji in UI copy
- Start Cursor / Anthropic only after the current Qoder milestone is explicitly confirmed complete; its detailed checklist is local-only in `docs/PLAN.md`. Qoder CN is that milestone (`provider=qoder` + `region=cn`); do not spawn a full `qoderclicn` per request
- Invent reasoning levels a model does not declare. Catalog effort wins: keep `onlyReasoning` models locked (DeepSeek is `high`), and do not give WorkBuddy a Trae-style Max switch or send a context-window switch on chat
- Change the SQL bytes of a shipped SQLite migration in `internal/store/migrations.go`. Tabs, spaces, and comments inside the raw string count. `gofmt` on the Go around it is fine; indenting the SQL is not. Existing databases panic on boot with `checksum mismatch`
