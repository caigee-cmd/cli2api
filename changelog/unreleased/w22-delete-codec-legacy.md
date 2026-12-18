### English

- Removed the `internal/core/codec/legacy` dual-stack bridge (W22). Gateway `/v1/chat/completions`, `/v1/messages`, and `/v1/responses` now always ingress through `translate.ParseChat` / `ParseMessages` / `ParseResponses` (`codec.Decode*` + IR ClientParams overlay); `CLI2API_ENGINE` is a no-op env and runtime stays ModeV2.

### 中文

- 删除 `internal/core/codec/legacy` 双栈桥（W22）。Gateway `/v1/chat/completions`、`/v1/messages`、`/v1/responses` 入站统一走 `translate.ParseChat` / `ParseMessages` / `ParseResponses`（`codec.Decode*` + IR ClientParams overlay）；`CLI2API_ENGINE` 为 no-op 环境变量，运行时保持 ModeV2。
