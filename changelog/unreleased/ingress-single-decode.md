### English

- `/v1/responses` now reuses the top-level members already decoded during validation for both the IR overlay and compatibility translation. Long input arrays are checked structurally without allocating a `RawMessage` per turn, taking the 20-turn parse benchmark from about 190 us / 133 allocations to about 59 us / 55 allocations.
- The Anthropic Messages ingress no longer decodes the same body once for the wire struct and again for an identical IR overlay, and the shared request reader no longer copies/validates the whole body before protocol parsing. The 300 KB request-read benchmark drops from about 290 us to 18 us, while Messages parsing drops from roughly 52-77 us / 99 allocations to about 26 us / 61 allocations.

### 中文

- `/v1/responses` 现在直接复用校验阶段已解码的顶层成员来完成 IR 覆盖和兼容转换；长输入数组改为结构化检查，不再为每个 turn 分配一个 `RawMessage`。20 turn 的解析基准从约 190 微秒 / 133 次分配降到约 59 微秒 / 55 次分配。
- Anthropic Messages 入口不再先解码 wire 结构、再为相同的 IR 覆盖重复解码整包；共享请求读取器也不再在协议解析前复制并校验整个请求体。300 KB 请求体读取基准从约 290 微秒降到 18 微秒，Messages 解析从约 52-77 微秒 / 99 次分配降到约 26 微秒 / 61 次分配。
