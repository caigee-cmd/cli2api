### English

- Moved proxy Parse / NewTransport / Effective / Redact into `internal/core/transport`. `internal/proxy` is now a thin compatibility re-export. Removed unused schedule wrappers and executor allowlist re-exports that only served tests.

### 中文

- 将 proxy 的 Parse / NewTransport / Effective / Redact 迁入 `internal/core/transport`。`internal/proxy` 现为薄兼容再导出。删除仅服务测试的 schedule 薄封装与 executor allowlist 再导出。
