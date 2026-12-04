package gateway

import (
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
)

const (
	defaultFirstFrameTimeout = 2 * time.Minute
	firstFrameWatchBuffer    = 1 << 20
)

// resolveFirstFrameTimeout reads CLI2API_STREAM_FIRST_FRAME_TIMEOUT_MS. This
// window starts only after the upstream response head arrived; it is separate
// from connect and first-byte deadlines because a proxy can return 200 and
// then black-hole the SSE body indefinitely.
func resolveFirstFrameTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("CLI2API_STREAM_FIRST_FRAME_TIMEOUT_MS"))
	if raw == "" {
		return defaultFirstFrameTimeout
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		return defaultFirstFrameTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

// firstFrameGuard wraps an upstream body and closes it if no frame carrying a
// non-empty data field arrives within the window. Heartbeat comments and blank
// frames do not stop the timer: only a protocol payload counts as progress.
type firstFrameGuard struct {
	body     io.Reader
	closer   io.Closer
	timeout  time.Duration
	timer    *time.Timer
	timedOut atomic.Bool
	seen     atomic.Bool
	stopOnce sync.Once
	tail     []byte
}

func guardFirstFrame(body io.Reader) (io.Reader, func()) {
	if body == nil {
		return body, func() {}
	}
	guard := &firstFrameGuard{body: body, timeout: resolveFirstFrameTimeout()}
	if closer, ok := body.(io.Closer); ok && guard.timeout > 0 {
		guard.closer = closer
		guard.timer = time.AfterFunc(guard.timeout, func() {
			guard.timedOut.Store(true)
			_ = closer.Close()
		})
	}
	return guard, guard.Stop
}

func (g *firstFrameGuard) Stop() {
	g.stopOnce.Do(func() {
		if g.timer != nil {
			g.timer.Stop()
		}
	})
}

func (g *firstFrameGuard) Read(p []byte) (int, error) {
	n, err := g.body.Read(p)
	if n > 0 && !g.seen.Load() {
		g.inspect(p[:n])
	}
	if err != nil && g.timedOut.Load() {
		return n, executor.ErrStreamFirstFrameTimeout
	}
	return n, err
}

func (g *firstFrameGuard) inspect(chunk []byte) {
	g.tail = append(g.tail, chunk...)
	for {
		index := frameBoundary(g.tail)
		if index < 0 {
			if len(g.tail) > firstFrameWatchBuffer {
				g.tail = g.tail[len(g.tail)-firstFrameWatchBuffer/4:]
			}
			return
		}
		frame := g.tail[:index]
		g.tail = g.tail[index:]
		if sseFrameHasData(frame) {
			g.seen.Store(true)
			g.Stop()
			return
		}
	}
}

func frameBoundary(b []byte) int {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == '\n' && b[i+1] == '\n' {
			return i + 2
		}
		if i+3 < len(b) && b[i] == '\r' && b[i+1] == '\n' && b[i+2] == '\r' && b[i+3] == '\n' {
			return i + 4
		}
	}
	return -1
}

func sseFrameHasData(frame []byte) bool {
	for _, raw := range strings.Split(string(frame), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		if strings.TrimSpace(strings.TrimPrefix(line, "data:")) != "" {
			return true
		}
	}
	return false
}
