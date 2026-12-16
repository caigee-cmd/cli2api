### English

- Trae Solo prefers a raw-ish rebuild: when the client OpenAI chat body is available, Solo field mapping runs on that JSON map so `top_p` / `stop` / unknown members survive; streams keep Solo model, finish, and `token_usage` instead of synthesizing over them.
- Qoder COSY keeps more multimodal/document parts in `contents` (with `imageUrls` / thinking alignment), and tool-tag recovery / finish salvage run only when the upstream stream did not already send valid tool_calls / finish / usage.

### 中文

- Trae Solo 优先 raw-ish 重建：有客户端 OpenAI chat 原文时在 JSON map 上做 Solo 字段映射，保留 `top_p` / `stop` / 未知成员；流式优先使用 Solo 已给的 model、finish 与 `token_usage`，不再覆盖合成。
- Qoder COSY 在 `contents` 中少丢多模态/文档 part（并保持 `imageUrls` / thinking 对齐）；仅当上游未给出合法 tool_calls / finish / usage 时才做 tool-tag 恢复与 finish salvage。
