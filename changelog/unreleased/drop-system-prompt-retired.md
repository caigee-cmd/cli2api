### English

- Removed the `drop_system_prompt` account/provider switch and strip path end-to-end. Downstream harness system prompts always pass through; empty-system protocol placeholders (e.g. WorkBuddy 11128) remain. Legacy SQLite column stays unused at `0`.

### 中文

- 彻底删除「丢弃系统提示词」开关与剥离链路。下游 harness 的 system 永远透传；请求本身无 system 时仍保留协议占位（如 WorkBuddy 11128）。SQLite 遗留列固定写 `0`，不再对外暴露。
