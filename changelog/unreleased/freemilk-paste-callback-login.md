### English

- FreeMilk login now opens Google directly and finishes when you paste the `com.googleusercontent.apps…:/oauth2callback?code=…` redirect URL into the wizard. The old 127.0.0.1 forwarder never received the app-scheme redirect and could not be reached from a remote console.

### 中文

- FreeMilk 登录现在直接打开 Google，把 `com.googleusercontent.apps…:/oauth2callback?code=…` 回调地址粘贴进向导即可完成。原来的 127.0.0.1 转发收不到 App scheme 回调，部署在服务器上时浏览器也访问不到。
