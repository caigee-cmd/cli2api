### English

- OpenAI→Anthropic and OpenAI→Responses SSE conversion now treat `finish_reason` without `[DONE]` as incomplete when tool arguments are unfinished (would only normalize by inventing `{}`), matching the OpenAI chat relay. Complete tool turns without `[DONE]` still salvage.

### 中文

- OpenAI→Anthropic / OpenAI→Responses 转换路径：在只有 `finish_reason`、没有 `[DONE]`，且工具参数未完成（归一化只能凭空变成 `{}`）时，改为流不完整，与 OpenAI chat 中继一致。参数完整的 tool_calls 仍可补终端。