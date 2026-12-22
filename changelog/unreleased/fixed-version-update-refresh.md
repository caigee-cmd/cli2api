### English

- Managed updates now recognise a rebuilt fixed-version release by its release commit, install it safely with image-identity verification, and keep rollback images distinct even when the version string is unchanged.
- Launchers refresh an outdated host updater from the running application image instead of treating a reachable but stale daemon as fully installed.
- Default retry budgets now exhaust the eligible account set; the route wall-clock remains the hard safety bound.

### 中文

- 托管更新现在会按发布提交识别固定版本的重构发布；即使版本号不变，也会校验镜像身份后安全安装，并为回滚保留独立镜像。
- 启动脚本会从当前应用镜像刷新过旧的宿主机更新器，不再把“能连通但已过期”的守护进程误判为安装完成。
- 默认故障重试会走完所有可用账号，仍由整条路由的墙钟上限负责保护请求时长。