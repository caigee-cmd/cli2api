### English

- Kiro usage on `/v1/messages` reports the input Kiro measured and the output it produced. Estimated prompt-cache reads and writes are no longer included, so a billing client is not charged a cache-write price for a number Kiro did not send.

### 中文

- Kiro 在 `/v1/messages` 上报的用量只包含 Kiro 测到的输入和它产出的输出。不再附带本地估算的提示缓存读写，计费方不会把 Kiro 没返回的缓存写入按写入价计费。
