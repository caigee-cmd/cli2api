### English

- The overview live panel no longer rebuilds its queue on a timer, so the console stays responsive while many requests are in flight.
- A live poll that does not move a request updates the concurrency trace only. Slot flights, the sweep, and the glow stay as they are.

### 中文

- 总览实时面板不再按定时器重画队列，请求很多时控制台也不会卡住。
- 一次轮询如果没有请求换槽，只更新并发走势。槽位飞入、扫光和光晕保持原样。
