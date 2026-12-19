### English

- Canceled upstream responses (HTTP 499 / provider `canceled`) are now terminal: they no longer cool, demote, or rotate accounts, and worker transport failures use the same classified `upstream_unreachable` policy without inventing a cooldown. Provider rate-limit and queued retry hints are clamped, and quota reset hints from headers/bodies replace the local-midnight fallback.
- Sticky sessions now escape cleanly when the bound account is outside a requested provider region (including model-prefix and single-region API-key scopes), and content-seed affinity keys are isolated by API-key namespace even when the executor is called directly.
- Legacy Qoder child workers release and reuse ports, are stopped with a bounded graceful-then-kill wait that reaps the process, get a startup timeout watchdog that restarts unreachable workers without disturbing warming/login workers, and are stopped with their HOME removed when an account converts to in-process PAT credentials.
- SQLite backup pruning only considers real timestamped backup files and sorts by name instead of mtime, backup verification checks foreign keys and removes temp files on failure, and connection pragmas (`busy_timeout`, `synchronous=NORMAL`, WAL, foreign keys) are regression-tested after connection recycle.
- Managed updates validate every download redirect host, restore the previous host updater binary if replacement fails, clear maintenance/running flags after a successful update job, and reject invalid or oversized updater agent responses.

### 中文

- 上游返回取消（HTTP 499 / provider `canceled`）现在按终止错误处理：不再冷却、降权或切换账号；worker 传输失败使用统一的 `upstream_unreachable` 分类，不再凭空产生冷却时间。供应商限流与排队重试提示会被上限截断，响应头/响应体中的配额重置提示会覆盖本地午夜回退值。
- 当粘性会话绑定的账号不在请求指定的供应商区域（包括模型前缀与单区域 API Key 授权范围）时，会正常转义到可用区域；内容指纹回退生成的亲和键也按 API Key 命名空间隔离。
- 旧版 Qoder 子进程 worker 会释放并复用端口，停止时先优雅中断再强制结束并等待回收进程；新增启动超时看门狗，只重启真正不可达的 worker 而不打扰预热/待登录 worker；账号切换为进程内 PAT 凭据时会停止旧 worker 并清理其 HOME。
- SQLite 备份清理只处理真实时间戳命名的备份文件并按文件名排序，备份校验增加外键检查且失败时清理临时文件；连接回收后的 `busy_timeout`、`synchronous=NORMAL`、WAL 与外键 pragma 均有回归测试。
- 托管更新会校验每次下载重定向的目标主机，主机更新器替换失败时恢复原二进制，更新任务成功后清除维护/运行标记，并拒绝非法或过大的 updater agent 响应。