### English

- Production provider ID set is centralized in `adapters.ProductionProviderIDs()`; RegisterProviders panics on registry drift, and the Spec protocol matrix derives membership from that list.

### 中文

- 生产供应商 ID 集中在 `adapters.ProductionProviderIDs()`；RegisterProviders 在注册表漂移时 panic，Spec 协议矩阵从该列表派生成员资格。