### English
- Keep the console log ring O(1) when full, sample live heap without stopping the world, ship a slimmer Alpine runtime that copies only the Node binary (no npm layers), and reuse the pooled SSE scan buffer across provider upstream streams.

### 中文
- 控制台日志环满后保持 O(1) 写入；堆采样不再全停；运行时改为 Alpine 只拷贝 Node 二进制（无 npm 层）；各 provider 上游 SSE 复用扫描缓冲池。
