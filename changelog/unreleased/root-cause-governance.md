### English

- Added a unified admission layer with global, per-API-key, per-provider and progressive ingress memory budgets, plus a 90-second body read timeout that does not cap long-lived streaming responses.
- Hardened credential storage with an external AES-256-GCM key ring, verified encrypted migrations, durable request lifecycle/response state, and fail-closed startup checks.
- Added the gateway protocol surfaces and independent IRs for `/v1/embeddings` and Gemini `generateContent`, encrypted Responses `previous_response_id`/conversation state, and Anthropic ↔ Responses single-hop bridges with field-level capability errors. Providers without an explicit Embeddings or Gemini adapter slot return standard `unsupported_capability` errors rather than falling back to chat; current production providers do not yet declare Embeddings or Gemini slots.
- Unified provider/account reliability decisions and persistent updater state, including verified backups, rollback recovery, operator recovery and deployment preflight checks.
- Hardened managed updates with persisted fencing/revision metadata, pinned and resumable updater downloads, verified SQLite backups (`quick_check`, hash, readability), fail-closed traffic gating, full image/database/updater-binary rollback, authenticated operator recovery, rollback compatibility floors, and host preflight checks for loopback binding, SSH root-password login, host patches, published ports, and backup retention.

### 中文

- 新增统一入口准入层，覆盖全局、API Key、Provider 和渐进式请求体内存预算，并增加不限定长连接流式响应的 90 秒请求体读取超时。
- 强化凭据存储：外部 AES-256-GCM 密钥环、带校验与备份的加密迁移、持久化请求生命周期/响应状态以及 fail-closed 启动检查。
- 新增 `/v1/embeddings` 与 Gemini `generateContent` 网关入口及独立 IR、加密的 Responses `previous_response_id`/conversation 状态，以及 Anthropic ↔ Responses 单跳桥接和字段级能力错误。未显式提供 Embeddings 或 Gemini adapter 槽位的 Provider 返回标准 `unsupported_capability` 错误，绝不回退到 chat；当前生产 Provider 尚未声明 Embeddings 或 Gemini 槽位。
- 统一 Provider/账号可靠性决策与持久化更新器状态，加入备份校验、回滚恢复、运维恢复和部署安全 preflight。
- 强化托管更新：持久化 fencing/revision 元数据、固定摘要与断点续传的更新器下载、经过 `quick_check`/哈希/可读性校验的 SQLite 备份、全程 fail-closed 流量门禁、镜像/数据库/更新器二进制完整回滚、受认证的运维恢复、回滚兼容性下限，以及覆盖回环绑定、SSH root 密码登录、宿主补丁、端口暴露和备份保留策略的启动前 preflight。
