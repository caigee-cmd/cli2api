### English
- Reject cloud provider endpoint overrides that target loopback, private, or CGNAT addresses (and localhost hostnames); Kimi PrepareImport now validates raw base_url/oauth_host so poisoned imports cannot bypass the guard.

### 中文
- 拒绝指向回环、私网或 CGNAT 地址（以及 localhost 主机名）的云厂商端点覆盖；Kimi PrepareImport 改为校验原始 base_url/oauth_host，避免毒化导入绕过护栏。
