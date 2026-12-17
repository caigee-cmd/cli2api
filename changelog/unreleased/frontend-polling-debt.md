### English

- Overview cooling countdowns now share the console’s one-second clock instead of starting a private 1s timer on the page.
- Runtime log auto-refresh stops its interval while the tab is hidden, catches up on return, skips overlapping polls, and avoids a re-render when the page fingerprint is unchanged.
- Route-chain live timers tick from a visibility-aware animation frame (~200ms) instead of a fixed 100ms interval, so hidden tabs stop the clock without dulling the in-view progress animation.

### 中文

- 概览冷却倒计时改为共用控制台的一秒时钟，不再在页面上单独起 1 秒定时器。
- 运行时日志自动刷新在标签页隐藏时停掉定时器，回到前台再补一次，并避免重叠请求与页面指纹未变时的无重渲染。
- 路由链实时计时改为仅在可见时用动画帧驱动（约 200ms），隐藏标签页不再空转，前台进度动画仍保持流畅。
