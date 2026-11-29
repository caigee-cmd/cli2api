### English

- Console account import and admin endpoints now read the request body once and cap it at 1 MiB, so an oversized payload is rejected instead of buffered whole. The admin path also no longer consumes the body twice, which had left `login/pat` forwarding an empty payload.
- Account list routing (aliases and enabled models) now loads in two batched queries instead of two queries per account: a console refresh with N accounts drops from 2N+1 SQL round-trips to 3.
- Removed dead helpers and redundant branches flagged by `staticcheck`, including the nil-context call in stream-failure accounting and the unused value in the qoder check-in retry.
- The runtime image no longer ships the host updater binary or browser fonts, and `INSTALL_BROWSER=0` builds skip font packages entirely.

### 中文

- 控制台账号导入与账号管理接口改为只读取一次请求体，并统一限制 1 MiB；超大请求会被直接拒绝，不再整体读入内存。管理接口也不再重复消费请求体，修复 `login/pat` 可能转发空 body 的问题。
- 账号列表的别名与启用模型改为两条批量查询，控制台刷新 N 个账号的 SQL 往返从 2N+1 次降到 3 次。
- 清理 `staticcheck` 标记的死代码与冗余分支，包括流失败统计里的 nil context 调用和 qoder 签到重试中的无效赋值。
- 运行镜像不再携带宿主机 updater 二进制与浏览器字体；`INSTALL_BROWSER=0` 构建完全跳过字体包。
