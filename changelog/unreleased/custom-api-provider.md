### English

- Add a Custom API provider: one account is one endpoint (base URL + key), with OpenAI Chat Completions, Anthropic Messages, or Responses as the upstream wire and no reverse proxy.
- Custom endpoints get their catalog from `/models` or a manual model list, and their models are routed as `custom/<model>`.
- Console: "Add account" offers a Custom API form — base URL, key, the upstream protocol (OpenAI, Anthropic, Responses, or auto), and an optional model list.

### 中文

- 新增「自定义 API」供应商：一个账号就是一个端点（Base URL + 密钥），上游协议可选 OpenAI Chat Completions、Anthropic Messages 或 Responses，直连不走反代。
- 自定义端点按 `/models` 或手填列表生成 catalog，模型按 `custom/<model>` 路由。
- 控制台：「添加账号」新增「自定义 API」表单 —— Base URL、密钥、上游协议（OpenAI、Anthropic、Responses 或自动）以及可选的模型列表。
