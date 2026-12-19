### English

- Spec+Hooks `ApplyOutboundMap` now transforms a clone and only replaces the live body on full success, so a mid-list transform failure cannot leave a half-mutated outbound request.
- WorkBuddy and Trae `prepareBodyObj` return an error when the installed Spec+Hooks seam returns false, so chat paths fail closed instead of sending a partially prepared body. `ApplyOutboundJSON` no longer falls back to legacy prepare on transform errors.

### 中文

- Spec+Hooks 的 `ApplyOutboundMap` 改为在克隆上执行变换，仅在全部成功后写回，避免中间步骤失败留下半成品出站请求。
- WorkBuddy / Trae 的 `prepareBodyObj` 在 Spec+Hooks 接缝返回 false 时返回错误，聊天路径失败关闭而不是发送半成品。`ApplyOutboundJSON` 在变换失败时不再回退到 legacy prepare。