### English

- Keep business traffic blocked during managed updates while allowing the host updater's readiness probe to verify the recreated container, preventing same-version update and rollback deadlocks without accepting writes that a rollback could discard.

### 中文

- 托管更新期间继续拦截业务流量，仅允许宿主更新器通过就绪探测校验重建后的容器，既避免同版本更新与回滚互锁，也不会接收可能被回滚丢弃的写入。
