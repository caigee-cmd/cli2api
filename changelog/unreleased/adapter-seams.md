### English

- Runtime no longer imports the Qoder provider package: child-process worker HOME/spawn, login admin, catalog/quota fallback, and liveness probes go through the provider `WorkerRuntime` seam (`Adapter.Worker`, with a default registration for bare registries). Qoder native-v1 accounts keep the worker path and PAT accounts stay in-process.
- v2 Spec+Hooks identity adapters now declare an explicit `IdentityContract` (`profile_none` for ClientParams-only custom, `typed_builder` with the owning request builder for the rest). Conformance enforces it in both directions: declared identity adapters must be byte-exact identity with no trace, and undeclared adapters must expose at least one TransformID.

### 中文

- runtime 不再 import Qoder provider 包：子进程 worker 的 HOME/spawn、登录 admin、catalog/quota 兜底与存活探测统一走 provider `WorkerRuntime` seam（`Adapter.Worker`，裸注册表走默认注册）。Qoder native-v1 账号继续走 worker，PAT 账号保持进程内运行。
- v2 Spec+Hooks 身份适配器现在显式声明 `IdentityContract`（仅 ClientParams 的 custom 为 `profile_none`，其余为 `typed_builder` 并注明所属请求 builder）。conformance 双向守卫：声明 identity 的必须逐字节原样返回且无 trace，未声明的必须至少暴露一个 TransformID。