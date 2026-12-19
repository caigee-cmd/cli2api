### English
- Make CloudDialGuardExempt an atomic flag so dial-guard tests can toggle it without racing ApplyCloudDialGuard under go test -race.

### 中文
- 将 CloudDialGuardExempt 改为原子标志，避免 dial 护栏测试在 go test -race 下与 ApplyCloudDialGuard 竞态。