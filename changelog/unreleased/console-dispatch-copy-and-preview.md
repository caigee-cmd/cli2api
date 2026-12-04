### English

- Dispatch-group copy now states what the routing actually does: `max_attempts` counts dispatches of the requested logical model, and checked accounts expand into seats in check order, so a later member is no longer described as a failure backup.
- Model pool preview keeps "no preview yet" apart from "no candidate": an empty result says so instead of falling back to the draft rows, and a failed preview no longer shows a stale path.

### 中文

- 调度组文案改为说明真实路由行为：`max_attempts` 统计的是所请求逻辑模型的派发次数，勾选的账号会按勾选顺序展开成座位，后面的成员不再被描述成失败备份。
- 调度组预览把「还没预览」和「没有候选」分开：空结果显示提示而不是退回草稿行，预览失败也不再显示过期路径。
