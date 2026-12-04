### English
- Stop tracking local SQLite files (`qoder.db`, `qoder.snapshot.db`). They stay on disk for the running instance but no longer enter new commits or working trees, so the current head no longer carries 64 MB of runtime state. Existing history is unchanged; shrinking an already-cloned repository still needs a separate history rewrite.
- Each background maintenance sweep now loads accounts, maintenance state, and provider quota policy once per tick instead of once per account; the console account list reads maintenance in one query rather than N+1.

### 中文
- 不再跟踪本地 SQLite 文件（`qoder.db`、`qoder.snapshot.db`）：文件仍保留在运行实例的磁盘上，但不再进入新提交与工作树，当前 HEAD 不再携带 64 MB 运行时数据。历史记录保持不变；已克隆仓库如需真正瘦身仍需单独的历史重写。
- 每轮后台维护改为每个周期只读取一次账号、维护状态与 provider 额度策略，不再按账号逐条查询；控制台账号列表维护信息由 N+1 查询改为一次查询。
