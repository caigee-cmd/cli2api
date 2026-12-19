### English

- Console pages now share one provider-list cache, one system-update status and poller, and a single account-list load on mount, avoiding duplicate `/api/providers`, `/api/system/update`, and `/api/accounts` requests; signing in no longer fetches the overview summary twice.
- Account cards clear expired cooldown status from live events, surface card action failures as toasts, keep concurrent account actions independent, and only offer browser or PAT login methods the provider supports.
- Kiro region and OpenCode Go/Zen labels are localized, aggregation-only API keys no longer render with a Qoder mark, and newly created key secrets stay only in the one-time reveal modal.
- Usage, cost, and log views replace stale rows with skeletons while filters change and ignore out-of-order responses, custom time ranges start with a valid default, model probes run in batches of 100, and the dead live-detail link was removed.

### 中文

- 控制台各页面共享供应商列表缓存、系统更新状态与轮询器，账号页首次挂载只加载一次账号列表，避免重复请求 `/api/providers`、`/api/system/update` 和 `/api/accounts`；登录时也不再重复拉取概览摘要。
- 账号卡片会根据实时事件清除过期的「冷却中」状态，卡片操作失败会弹出提示，多个账号的并发操作互不覆盖，并且只展示供应商实际支持的浏览器登录或 PAT 登录方式。
- Kiro 区域与 OpenCode Go/Zen 的账号与供应商标签已本地化，仅聚合模型的 API 密钥不再显示 Qoder 图标，新建密钥的明文只保留在一次性展示弹窗中。
- 用量、费用和日志视图在切换筛选时用骨架屏替换旧数据并忽略乱序响应，自定义时间范围会预填有效默认值，模型检查按每批 100 个分批执行，并移除了指向不存在页面的实时详情链接。
