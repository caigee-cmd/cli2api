### English
- Slim the runtime image to Alpine and ship only the pinned Qoder CLI JS bundles at `/opt`, cut managed SQLite backup retention to 3, and prune deploy cutover dumps from `/data/backups` so disk cannot accumulate multi-hundred-megabyte residues.
- Reuse pooled SSE scanner buffers on the OpenAI / Anthropic / Responses relay paths to cut per-stream allocations.

### 中文
- 运行时镜像改为 Alpine，仅打入钉选的 Qoder CLI JS bundle 到 `/opt`；托管 SQLite 备份保留数降为 3，并清理 `/data/backups` 中的部署切流残留，避免磁盘堆到数百 MB。
- OpenAI / Anthropic / Responses SSE 中继复用 scanner buffer 池，降低每条流的分配。