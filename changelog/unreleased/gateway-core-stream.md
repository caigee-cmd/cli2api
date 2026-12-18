### English

- Moved SSE framing and OpenAI chat delta/usage parsers into `internal/core/stream`. Gateway keeps HTTP auth and Relay* orchestration (tool-name restore, hop selection, executor error classify) as a thin protocol shell.

### 中文

- SSE 成帧与 OpenAI chat delta/usage 解析迁入 `internal/core/stream`。Gateway 保留 HTTP 鉴权与 Relay* 编排（工具名还原、hop 选择、executor 错误分类），作为更薄的协议壳。
