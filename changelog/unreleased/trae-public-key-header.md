### English

- Trae CN catalog and chat requests no longer send `X-Device-Public-Key` as a request header. The PEM value contained newlines, which made Go reject the request with `invalid header field value` and left the account without a model catalog. The device public key is still sent in `DeviceInfo.DevicePublicKey` on login and token exchange.

### 中文

- Trae 国内版拉取模型目录和聊天时不再把 `X-Device-Public-Key` 作为请求头发送。PEM 里带换行符，Go 会直接以 `invalid header field value` 拒绝请求，导致账号拿不到模型目录。设备公钥仍会通过登录和换 token 的 `DeviceInfo.DevicePublicKey` 发送。
