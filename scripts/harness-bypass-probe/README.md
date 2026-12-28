# harness-bypass-probe

Live A/B (Codex) plus LIVE_SKIP conclusions for every registry provider.
See [`docs/HARNESS_BYPASS.md`](../../docs/HARNESS_BYPASS.md).

```bash
go run ./scripts/harness-bypass-probe -provider=all -model gpt-6-luna
go run ./scripts/harness-bypass-probe -provider=codex
```

Outputs under `artifacts/probe/` (gitignored). Do not commit tokens or SSE dumps.
