### English

- Spec+Hooks prepare is wired into live chat for WorkBuddy, Trae, Kimi, Zhipu, FreeMilk, OpenCode, and Custom/OpenAI-compat via `engine.ApplyOutbound*` / `MaybePrepareJSON`. `CLI2API_ENGINE_CUSTOM` aliases `ENGINE_OPENAICOMPAT`. Gateway ingress is exclusive IR; upstream HTTP uses `core/transport.Factory`; route final pick uses `core/route.SelectStateful`. Adaptive scoring lives in `core/route`.

### 中文

- Spec+Hooks prepare 经 `engine.ApplyOutbound*` / `MaybePrepareJSON` 接到 WorkBuddy、Trae、Kimi、Zhipu、FreeMilk、OpenCode 与 Custom/OpenAI-compat。`CLI2API_ENGINE_CUSTOM` 与 `ENGINE_OPENAICOMPAT` 互为别名。Gateway 入站独占 IR；上游 HTTP 走 `core/transport.Factory`；路由终选走 `core/route.SelectStateful`。Adaptive 打分在 `core/route`。
