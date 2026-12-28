### English

- `/v1/models` now advertises each model's declared maximum context window, input limit, and output limit instead of assuming a single window for every provider.
- Outbound requests clamp the client's `max_tokens` to what the model declares, so an over-large limit no longer reaches an upstream that would reject it.
- Native chat relays enforce the same declared limits as the typed request builders.
- Aggregated models report the safe intersection of their members' limits rather than the largest one.

### 中文

- `/v1/models` 现在公布每个模型声明的最大上下文窗口、输入上限和输出上限，不再对所有供应商假设同一个窗口。
- 出站请求会把客户端的 `max_tokens` 收敛到模型声明的上限，超限的取值不会再发给会拒绝它的上游。
- 原生 chat 转发路径与类型化请求构造路径执行同一套声明上限。
- 聚合模型报告其成员上限的安全交集，而不是其中最大的那个。
