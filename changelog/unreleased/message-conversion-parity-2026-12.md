### English

- Anthropic document blocks now survive the Chat translation: plain-text documents become text, base64 PDFs become OpenAI `file` parts, and document URLs become readable text markers.
- Claude server tool blocks (`server_tool_use`, `web_search_tool_result`, `mcp_tool_result`, and similar) degrade to bounded text instead of failing the whole request; unknown future block types do the same.
- Tool results now carry the originating function name and an empty result becomes `(no output)`, so OpenAI-compatible upstreams that validate tool messages no longer reject them.
- `top_k` and extended `thinking` objects are forwarded to Anthropic-protocol upstreams and stripped from generic OpenAI bodies. Single image/file content stays an array instead of a bare object.
- OpenAI `file` / Responses `input_file` parts map to Anthropic document blocks; Responses tool outputs can carry images; `content_filter` maps to Anthropic `refusal`.
- Anthropic streaming closes an open text block before late reasoning starts, avoiding mismatched content-block types.

### 中文

- Anthropic document 块现在能穿过 Chat 转换：纯文本文档变成文本，base64 PDF 变成 OpenAI `file` 部件，文档 URL 变成可读文本标记。
- Claude 服务端工具块（`server_tool_use`、`web_search_tool_result`、`mcp_tool_result` 等）降级为有界文本，不再让整个请求失败；未知的新块类型同样降级。
- tool_result 现在携带原始函数名，空结果变成 `(no output)`，避免校验 tool 消息的 OpenAI 兼容上游直接拒绝。
- `top_k` 和扩展 `thinking` 对象会透传给 Anthropic 协议上游，并从通用 OpenAI body 中移除；单张图片/文件内容保持数组，不再变成裸对象。
- OpenAI `file` / Responses `input_file` 映射为 Anthropic document 块；Responses 工具结果可以携带图片；`content_filter` 映射为 Anthropic 的 `refusal`。
- Anthropic 流式在迟到的 reasoning 开始前先关闭已打开的文本块，避免 content block 类型不匹配。
