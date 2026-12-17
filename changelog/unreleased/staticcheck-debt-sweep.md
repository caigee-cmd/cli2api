### English

- Swept the tree with staticcheck 2026.2.2 and cleared all findings: removed two dead assignments (the unused `toolBlocks` map value in the OpenAI-compatible stream translator and the campaign-list result overwritten on the Qoder check-in retry), passed a real context instead of `nil` to the request-context cancellation check, split test assertions that called stateful `Acquire`/`Consume` twice in one boolean expression, and applied the style fixes (unconditional `TrimSuffix`/`TrimPrefix`, lowercase error strings, HTTP status constants, struct-to-struct conversion).
- Documented the remaining SA1019 deprecations as intentional protocol compatibility: raw EC coordinates for the CodeArts DPoP JWK and RSA PKCS#1 v1.5 encryption for the Qoder/QwenWork auth payloads, which the upstream endpoints require.
- Ran `go mod tidy` so `gopkg.in/yaml.v3` is recorded as a direct dependency; `go mod tidy -diff` is clean.

### 中文

- 用 staticcheck 2026.2.2 全量扫描并清零：删除两处死赋值（OpenAI 兼容流翻译器中未使用的 `toolBlocks` map 取值、Qoder 签到重试后被无条件覆盖的活动列表结果），请求上下文取消检查改用真实 context 而非 `nil`，把在一个布尔表达式里重复调用有状态 `Acquire`/`Consume` 的测试断言拆成独立语句，并完成风格修正（无条件 `TrimSuffix`/`TrimPrefix`、错误串小写、HTTP 状态码常量、结构体类型转换）。
- 对剩余 SA1019 弃用告警注明为协议必需：CodeArts DPoP JWK 的原始 EC 坐标，以及 Qoder/QwenWork 鉴权载荷的 RSA PKCS#1 v1.5 加密，均为上游端点要求的兼容算法。
- 执行 `go mod tidy`，将 `gopkg.in/yaml.v3` 正确记录为直接依赖；`go mod tidy -diff` 已干净。
