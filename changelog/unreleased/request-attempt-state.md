### English

- Record per-attempt request state (`kind`, `state`, whether the request went upstream, and the error code) so a failed round explains where it stopped.
- Compile the aggregation pipeline with the classifier in one place, so a logical-model dispatch keeps its own target list and grant scope.

### 中文

- 每次尝试记录请求状态（类型、状态、是否已发往上游、错误码），失败的一轮能说明停在哪一步。
- 聚合管线与分类器在同一处编译，逻辑模型分发的目标列表与授权范围保持一致。
