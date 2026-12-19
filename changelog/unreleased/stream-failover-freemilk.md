### English

- Stream failover re-checks committed SSE headers after each account pick and freezes the route hint once the heartbeat has flushed, so a later attempt cannot run under another account identity.
- FreeMilk OAuth refresh is now single-flighted per account (store re-read before exchange) to avoid concurrent refresh-token stampede.

### 中文

- 流式 failover 在每次选号后会再次检查已提交的 SSE 响应头，heartbeat 刷新后会冻结路由提示，避免后续尝试套用其他账号身份。
- FreeMilk OAuth 刷新现按账号 singleflight（兑换前重读仓储），避免并发刷新令牌冲突。
