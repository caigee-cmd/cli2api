### English

- Anthropic-compatible stream conversion writes content deltas directly into a reused buffer instead of re-marshaling every chunk, and OpenAI SSE relays no longer validate each payload twice or rebuild per-frame slices.
- Tool-name sanitization decodes only the name-bearing fields, and route selection avoids per-candidate provider/region normalization, redundant region scans, and reflection-based sorting.
- The account pool indexes accounts by ID, turning in-flight slot acquire/release, success/failure bookkeeping, and catalog/quota updates into constant-time lookups instead of full-pool scans.

### 中文

- Anthropic 兼容流转换直接把内容增量写入复用缓冲，不再对每个分片重复 marshal；OpenAI SSE 转发不再对每个载荷做两次校验，也不再逐帧重建切片。
- 工具名净化只解码包含名称的字段；路由选择不再逐候选重复规范化 provider/region、重复扫描 region，也不再使用基于反射的排序。
- 账号池按 ID 建立索引，在途槽位的获取/释放、成功/失败记账以及目录/额度更新由全池扫描变为常数时间查找。
