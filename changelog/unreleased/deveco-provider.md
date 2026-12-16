### English

- New experimental provider: Huawei DevEco Code (`deveco`, CN only) via Huawei browser OAuth (loopback or a pasted callback URL). Chat forwards to cn.devecostudio.huawei.com with the DevEco header set, the DevEco request-body normalizations, context-overflow rewriting, a per-account concurrency gate, and an exitSessionQueue slot release after each turn. The model catalog comes from /codeGenie/modelConfig.

### 中文

- 新增实验性提供商：华为 DevEco Code（`deveco`，仅国内），走华为浏览器 OAuth 登录（loopback 或粘贴回调地址）。聊天转发到 cn.devecostudio.huawei.com，带 DevEco 必需 header、请求体改写、上下文溢出改写、每账号并发门，以及每轮结束时的 exitSessionQueue 槽位释放。模型目录来自 /codeGenie/modelConfig。
