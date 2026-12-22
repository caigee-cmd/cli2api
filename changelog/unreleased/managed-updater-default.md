### English

- Official deployment launchers now install and verify the required host updater automatically, so managed updates need no recurring host commands.
- Managed updates default to the canonical upstream release and image; `CLI2API_UPDATE_SOURCE=fork` switches to this personal fork.
- System → Updates now has a visual source selector for the two trusted repositories; the host updater persists the choice and switches both release checks and image pulls.
- Compose keeps the historical `qoder-data` volume name so existing standalone deployments can switch to the managed updater without moving account data.
- Compose now defaults the host bind to loopback, with `CLI2API_HOST_BIND` available for an explicitly protected external listener.

### 中文

- 官方部署启动脚本现在会自动安装并验证必需的宿主机更新器，后续托管更新无需反复登录服务器敲命令。
- 托管更新默认使用上游发布与镜像；设置 `CLI2API_UPDATE_SOURCE=fork` 可切换到本人分支。
- System → Updates 新增可视化更新源选择器，可在两个受信任仓库间切换；宿主机更新器会持久化选择，并同步切换版本检查与镜像拉取。
- Compose 保留历史 `qoder-data` 卷名，已有独立部署切换到托管更新器时无需迁移账号数据。
- Compose 默认只绑定回环地址；确有受保护的外部入口时可用 `CLI2API_HOST_BIND` 显式调整。
