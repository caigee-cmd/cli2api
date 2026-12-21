### English

- Console assets now ship with cache validators and precompressed bodies: content-hashed bundles are immutable for a year, the SPA shell revalidates every navigation, and gzip cuts a cold console load from about 3 MB to about 0.9 MB.

### 中文

- 控制台静态资源改为带校验与预压缩：带哈希的包长期 immutable 缓存，SPA 外壳每次导航都重新校验，gzip 让首次打开控制台从约 3 MB 降到约 0.9 MB。
