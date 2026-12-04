### English

- Add `internal/toolcall`: one canonical model of tool declarations, tool choice, argument repair, native call identity and rendering, so protocols stop each re-implementing the contract.
- Validate `tools`, `tool_choice` and `parallel_tool_calls` through that parser in the shared chat-request validation every protocol entry runs, so an orphan `auto` degrades to unspecified while `required` or a named choice fails instead of silently dropping the tool request.

### 中文

- 新增 `internal/toolcall`：工具声明、工具选择、参数修复、原生调用身份与渲染只有一份规范模型，协议层不再各自实现这套契约。
- Responses 入口与各协议的共用请求校验都通过该解析器校验 `tools`、`tool_choice`、`parallel_tool_calls`：孤立的 `auto` 降级为未指定，`required` 或指定工具则校验失败，不再静默丢弃工具请求。

