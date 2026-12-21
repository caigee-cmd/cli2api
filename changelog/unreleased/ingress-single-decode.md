### English

- `/v1/responses` now reuses the top-level members already decoded during validation for both the IR overlay and compatibility translation. Long input arrays are checked structurally without allocating a `RawMessage` per turn, taking the 20-turn parse benchmark from about 190 us / 133 allocations to about 59 us / 55 allocations.
- The Anthropic Messages ingress no longer decodes the same body once for the wire struct and again for an identical IR overlay, and the shared request reader no longer copies/validates the whole body before protocol parsing. The 300 KB request-read benchmark drops from about 290 us to 18 us, while Messages parsing drops from roughly 52-77 us / 99 allocations to about 26 us / 61 allocations.
- `/v1/responses` no longer copies and re-parses the whole body to read the declared tool names: the members decoded during validation are reused, which takes that step from about 215 us and 48 KB of allocation to about 14 us and 6.8 KB on a 120-turn Codex body.
- A converted stream no longer keeps the whole completion in memory when the target protocol emits each delta as it arrives: a 200 KB completion costs about 0.9 MB less and converts about 17% faster.
- An account parked by a quota cool-down now recovers as soon as a fresh quota snapshot proves capacity, for every provider and not only Devin.

### 中文

- `/v1/responses` 现在直接复用校验阶段已解码的顶层成员来完成 IR 覆盖和兼容转换；长输入数组改为结构化检查，不再为每个 turn 分配一个 `RawMessage`。20 turn 的解析基准从约 190 微秒 / 133 次分配降到约 59 微秒 / 55 次分配。
- Anthropic Messages 入口不再先解码 wire 结构、再为相同的 IR 覆盖重复解码整包；共享请求读取器也不再在协议解析前复制并校验整个请求体。300 KB 请求体读取基准从约 290 微秒降到 18 微秒，Messages 解析从约 52-77 微秒 / 99 次分配降到约 26 微秒 / 61 次分配。
- `/v1/responses` 不再为了读取工具声明而复制并重新解析整个请求体：校验阶段已经解码的成员被直接复用，120 轮 Codex 请求体上这一步从约 215 微秒 / 48 KB 分配降到约 14 微秒 / 6.8 KB。
- 转换流在目标协议逐条下发增量时不再保留整段回复：200 KB 的回复少占用约 0.9 MB，转换速度提升约 17%。
- 因配额冷却被停用的账号，只要新的配额快照证明仍有容量就会立即恢复；这条路径现在覆盖所有 provider，而不只有 Devin。
