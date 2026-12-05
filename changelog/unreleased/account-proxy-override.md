### English

- Each account can set its own outbound proxy again. Leave it blank to use that provider and region's proxy, then the global proxy. `direct` or `none` bypasses both.
- A proxy saved on an account before provider settings is used again when it differs from the current provider proxy. A saved value that matches the provider proxy is cleared, so later changes to the provider proxy still apply. Accounts added after provider settings, with no proxy of their own, keep inheriting.

### 中文

- 每个账号可以再次单独设置出站代理。留空则使用该供应商和区域的代理，再留空则使用全局代理。填写 `direct` 或 `none` 会同时绕过这两层。
- 供应商策略出现之前写在账号上的代理，如果和当前供应商代理不同，会重新生效。和供应商代理相同的旧值会被清掉，之后修改供应商代理仍然对这个账号生效。供应商策略上线后新增、且自己没有代理的账号，继续继承。
