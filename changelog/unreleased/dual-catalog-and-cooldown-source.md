### English

- Split the model catalog into an upstream list and a gateway-allowed list (`catalog=upstream|allowed`); account model views and provider pickers use upstream, while `/v1/models` and other console lists stay gateway-allowed.
- Replace Accounts “Refresh credits” with “Update account status”, which refreshes quota and upstream catalogs then rebuilds the shared display catalog.
- Tag account cooldowns as upstream or gateway and show both clocks on the account card.

### 中文

- 模型目录拆成上游可用与网关允许（`catalog=upstream|allowed`）；账号模型与供应商勾选用上游，`/v1/models` 与其它控制台列表用网关允许。
- 账号页「刷新积分」改为「更新账号状态」：刷新积分与上游目录后重建展示目录。
- 账号冷却区分上游 / 网关，并在账号卡分别展示。
