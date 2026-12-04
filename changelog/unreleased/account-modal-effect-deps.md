### English

- Account check-in records and models modals now declare their data-loader effect dependencies explicitly via `useCallback`, eliminating stale-closure risk when the loader later gains inputs. Pagination size stays stable across account switches, with no duplicate refetch on page-size change.

### 中文

- 打卡记录与账号模型弹窗的数据加载 effect 现在通过 `useCallback` 显式声明依赖，避免加载函数后续新增入参时产生陈旧闭包；切换账号时分页尺寸保持稳定，调整分页尺寸时不会重复拉取。
