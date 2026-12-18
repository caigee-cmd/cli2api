### English

- Optimization closeout: exclusive IR / `SelectStateful` / Spec+Hooks; `CLI2API_ENGINE` is a no-op ModeV2 (no DiffBodies / `[route-shadow]`); SSE framing + OpenAI delta/usage parsers live in `internal/core/stream` (gateway stays HTTP + Relay* orchestration); providers keep login/quota/chat IO with adapters owning Spec+Hooks/`RegisterProviders`; bench baselines in `docs/DEVELOPMENT.md`; local pprof archive under `artifacts/perf/` (`docs/PERF.md`); `deadcode` allowlist semantics in `docs/deadcode-allowlist.md`.

### 中文

- 优化收口：入站 IR / `SelectStateful` / Spec+Hooks 独占；`CLI2API_ENGINE` 为 no-op ModeV2（无 DiffBodies / `[route-shadow]`）；SSE 成帧与 OpenAI delta/usage 解析在 `internal/core/stream`（gateway 保留 HTTP + Relay* 编排）；providers 保留登录/配额/上游 chat IO，adapters 负责 Spec+Hooks/`RegisterProviders`；bench 基线见 `docs/DEVELOPMENT.md`；本地 pprof 归档 `artifacts/perf/`（`docs/PERF.md`）；`deadcode` 语义见 `docs/deadcode-allowlist.md`。
