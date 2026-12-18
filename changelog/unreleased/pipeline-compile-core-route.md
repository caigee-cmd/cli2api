### English

- Moved aggregation document compile (`CompilePipeline`, `CollectPipeline`, `ClassifierTargets`) into `internal/core/route`. Seat/classifier types and pipeline version constants stay in `accounts`; call sites (executor/control/console) use `route.*`.

### 中文

- 将聚合文档编译（`CompilePipeline` / `CollectPipeline` / `ClassifierTargets`）迁入 `internal/core/route`。Seat/分类器类型与 pipeline 版本常量仍在 `accounts`；调用方（executor/control/console）改用 `route.*`。
