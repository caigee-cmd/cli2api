### English
- Clear apk cache in the runtime image, add a container healthcheck on `/health`, reclaim SQLite freelist with VACUUM after request-log purge when enough pages are free, and avoid per-line string copies on the native Anthropic SSE relay path.

### 中文
- 运行时镜像清理 apk 缓存，并为 `/health` 增加容器健康检查；请求日志清理后在空闲页足够时 VACUUM 回收 SQLite；原生 Anthropic SSE 中继避免逐行 string 拷贝。