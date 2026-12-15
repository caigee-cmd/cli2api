### English

- API keys can be copied again from the API keys page after re-entering the current console key. The server keeps an encrypted copy and never includes the secret in list responses.
- Keys created before this change only have a hash, so the copy dialog offers a replacement-key notice instead of a secret.

### 中文

- API 密钥现在可以在「API 密钥」页再次复制：输入当前控制台密钥验证通过后，服务端才会解密并返回明文；列表接口不会返回密钥。
- 本次改动前创建的密钥只保存了哈希，复制弹窗会提示新建一把替换密钥，无法恢复原文。