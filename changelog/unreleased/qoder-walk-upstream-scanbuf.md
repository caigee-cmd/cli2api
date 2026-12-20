### English

- Reuse the pooled SSE scan buffer in Qoder walkUpstreamCosy instead of allocating a fresh 64KiB scanner buffer per Cosy walk.

### 中文

- Qoder walkUpstreamCosy 改为复用池化 SSE 扫描缓冲，避免每次 Cosy 遍历新分配 64KiB scanner buffer。
