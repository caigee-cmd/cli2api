### English

- Add a Custom API provider: one account is one endpoint (base URL + key), with OpenAI Chat Completions, Anthropic Messages, or Responses as the upstream wire and no reverse proxy.
- Custom endpoints get their catalog from `/models` or a manual model list, and their models are routed as `custom/<model>`.

### 中文

- 新增「自定义 API」供应商：一个账号就是一个端点（Base URL + 密钥），上游协议可选 OpenAI Chat Completions、Anthropic Messages 或 Responses，直连不走反代。
- 自定义端点按 `/models` 或手填列表生成 catalog，模型按 `custom/<model>` 路由。
