### English

- Qoder chat no longer re-parses the pinned COSY public key on every attempt; the certificate is decoded once per process.
- The usage page mounts one row layout instead of both: at the server's 500-row cap the desktop table and the mobile card list were alive together, so a single hover on the share bar re-rendered a thousand rows.
- The providers page keeps its warm table during refreshes instead of replacing it with a full-page skeleton, and its empty state no longer prints the same sentence twice.

### 中文

- Qoder 聊天不再每次尝试都重新解析钉选的 COSY 公钥，证书每个进程只解析一次。
- 用量页只挂载一套行布局：在服务端 500 行上限下，桌面表格与移动卡片原本同时存在，分享条上移动一次鼠标就会重渲染上千行。
- 供应商页刷新时保留已有表格，不再整页换成骨架屏；空状态也不再重复同一句话。
