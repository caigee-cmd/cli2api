### English

- Anthropic Messages requests now decode the wire body and session aliases together. The thinking rectifier reuses that parsed model and only reparses when it actually rewrites the body, so long requests no longer pay a separate model decode and session-map decode.

### 中文

- Anthropic Messages 请求现在一次解析同时得到 wire 请求体和会话别名。thinking rectifier 直接复用已解析的 model，只有真正改写请求体时才重新解析；长请求不再额外支付一次 model 解码和会话 map 解码。
