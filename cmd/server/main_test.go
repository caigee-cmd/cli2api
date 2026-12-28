package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/config"
)

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *eventLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

type fakeApp struct {
	handler  http.Handler
	events   *eventLog
	draining atomic.Bool
}

func (a *fakeApp) Handler() http.Handler {
	if a.handler != nil {
		return a.handler
	}
	return http.NotFoundHandler()
}

func (a *fakeApp) SetDraining() {
	a.draining.Store(true)
	if a.events != nil {
		a.events.add("set_draining")
	}
}

type stubAddr string

func (a stubAddr) Network() string { return "tcp" }
func (a stubAddr) String() string  { return string(a) }

type stubListener struct {
	closed chan struct{}
	once   sync.Once
}

func newStubListener() *stubListener {
	return &stubListener{closed: make(chan struct{})}
}

func (l *stubListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *stubListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *stubListener) Addr() net.Addr { return stubAddr("127.0.0.1:0") }

type fakeHTTPServer struct {
	events        *eventLog
	serveErr      error
	shutdownErr   error
	closeErr      error
	started       chan struct{}
	shutdown      chan struct{}
	shutdownOnce  sync.Once
	shutdownCalls atomic.Int32
	closeCalls    atomic.Int32
}

func newFakeHTTPServer(events *eventLog, serveErr error) *fakeHTTPServer {
	return &fakeHTTPServer{
		events:   events,
		serveErr: serveErr,
		started:  make(chan struct{}),
		shutdown: make(chan struct{}),
	}
}

func (s *fakeHTTPServer) Serve(net.Listener) error {
	if s.events != nil {
		s.events.add("serve")
	}
	if s.started != nil {
		close(s.started)
	}
	if s.serveErr != nil {
		return s.serveErr
	}
	<-s.shutdown
	return http.ErrServerClosed
}

func (s *fakeHTTPServer) Shutdown(context.Context) error {
	s.shutdownCalls.Add(1)
	if s.events != nil {
		s.events.add("shutdown")
	}
	s.shutdownOnce.Do(func() { close(s.shutdown) })
	return s.shutdownErr
}

func (s *fakeHTTPServer) Close() error {
	s.closeCalls.Add(1)
	if s.events != nil {
		s.events.add("server_close")
	}
	return s.closeErr
}

type recordingHTTPServer struct {
	httpServer
	onShutdown func()
}

func (s *recordingHTTPServer) Shutdown(ctx context.Context) error {
	s.onShutdown()
	return s.httpServer.Shutdown(ctx)
}

func TestLoadDotEnv(t *testing.T) {
	t.Run("missing file is ignored", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.env")
		if err := loadDotEnv(path); err != nil {
			t.Fatalf("loadDotEnv() error = %v, want nil", err)
		}
	})

	t.Run("parse error fails closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "broken.env")
		if err := os.WriteFile(path, []byte("BROKEN=\"unterminated\n"), 0o600); err != nil {
			t.Fatalf("write .env: %v", err)
		}
		err := loadDotEnv(path)
		if err == nil {
			t.Fatal("loadDotEnv() error = nil, want parse error")
		}
		if errors.Is(err, os.ErrNotExist) {
			t.Fatalf("loadDotEnv() error = %v, should not be treated as missing file", err)
		}
	})
}

func TestRunReturnsListenError(t *testing.T) {
	events := &eventLog{}
	listenErr := errors.New("address already in use")
	deps := defaultRunDependencies()
	deps.listen = func(string, string) (net.Listener, error) {
		events.add("listen")
		return nil, listenErr
	}
	deps.newServer = func(string, http.Handler) httpServer {
		events.add("new_server")
		return nil
	}
	deps.wait = func(time.Duration) { events.add("drain_wait") }
	deps.logf = func(string, ...any) {}

	app := &fakeApp{events: events}
	err := runWith(context.Background(), config.Config{
		Host:            "127.0.0.1",
		Port:            8080,
		ReadyDrainDelay: time.Second,
		ShutdownTimeout: time.Second,
	}, app, deps)
	if !errors.Is(err, listenErr) {
		t.Fatalf("runWith() error = %v, want wrapped listen error", err)
	}
	if app.draining.Load() {
		t.Fatal("SetDraining() called after listen failure")
	}
	if got := events.snapshot(); len(got) != 1 || got[0] != "listen" {
		t.Fatalf("events = %v, want [listen]", got)
	}
}

func TestRunPropagatesServeError(t *testing.T) {
	events := &eventLog{}
	serveErr := errors.New("accept failed")
	listener := newStubListener()
	server := newFakeHTTPServer(events, serveErr)
	deps := defaultRunDependencies()
	deps.listen = func(string, string) (net.Listener, error) {
		events.add("listen")
		return listener, nil
	}
	deps.newServer = func(string, http.Handler) httpServer { return server }
	deps.wait = func(time.Duration) { events.add("drain_wait") }
	deps.logf = func(string, ...any) {}

	app := &fakeApp{events: events}
	err := runWith(context.Background(), config.Config{
		Host:            "127.0.0.1",
		Port:            8080,
		ReadyDrainDelay: time.Second,
		ShutdownTimeout: time.Second,
	}, app, deps)
	if !errors.Is(err, serveErr) {
		t.Fatalf("runWith() error = %v, want wrapped serve error", err)
	}
	if app.draining.Load() {
		t.Fatal("SetDraining() called after fatal serve error")
	}
	if server.shutdownCalls.Load() != 0 {
		t.Fatalf("Shutdown() calls = %d, want 0", server.shutdownCalls.Load())
	}
}

func TestRunGracefulShutdownOrdering(t *testing.T) {
	events := &eventLog{}
	listener := newStubListener()
	server := newFakeHTTPServer(events, nil)
	deps := defaultRunDependencies()
	deps.listen = func(string, string) (net.Listener, error) {
		events.add("listen")
		return listener, nil
	}
	deps.newServer = func(string, http.Handler) httpServer { return server }
	deps.wait = func(delay time.Duration) { events.add("drain_wait:" + delay.String()) }
	deps.logf = func(string, ...any) {}

	app := &fakeApp{events: events}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- runWith(ctx, config.Config{
			Host:            "127.0.0.1",
			Port:            8080,
			ReadyDrainDelay: 25 * time.Millisecond,
			ShutdownTimeout: 2 * time.Second,
		}, app, deps)
	}()

	select {
	case <-server.started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not start")
	}
	cancel()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("runWith() error = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runWith() did not finish after context cancellation")
	}

	want := []string{
		"listen",
		"serve",
		"set_draining",
		"drain_wait:25ms",
		"shutdown",
	}
	if got := events.snapshot(); !equalStrings(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if !app.draining.Load() {
		t.Fatal("SetDraining() was not called")
	}
	if server.shutdownCalls.Load() != 1 {
		t.Fatalf("Shutdown() calls = %d, want 1", server.shutdownCalls.Load())
	}
	if server.closeCalls.Load() != 0 {
		t.Fatalf("Close() calls = %d, want 0 after successful shutdown", server.closeCalls.Load())
	}
}

func TestRunGracefulShutdownWithRealHTTPServer(t *testing.T) {
	events := &eventLog{}
	addrCh := make(chan string, 1)
	var shutdownCalled atomic.Bool
	deps := defaultRunDependencies()
	deps.listen = func(string, string) (net.Listener, error) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			addrCh <- listener.Addr().String()
		}
		return listener, err
	}
	deps.newServer = func(addr string, handler http.Handler) httpServer {
		return &recordingHTTPServer{
			httpServer: &http.Server{
				Addr:              addr,
				Handler:           handler,
				ReadHeaderTimeout: time.Second,
				IdleTimeout:       time.Second,
			},
			onShutdown: func() {
				shutdownCalled.Store(true)
				events.add("shutdown")
			},
		}
	}
	deps.wait = func(time.Duration) {}
	deps.logf = func(string, ...any) {}

	var requests atomic.Int32
	app := &fakeApp{
		events: events,
		handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = io.WriteString(w, "ok")
		}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- runWith(ctx, config.Config{
			Host:            "127.0.0.1",
			Port:            0,
			ShutdownTimeout: 2 * time.Second,
		}, app, deps)
	}()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-result:
		t.Fatalf("runWith() exited before listening: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("server did not start listening")
	}

	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   2 * time.Second,
	}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + addr)
	if err != nil {
		cancel()
		t.Fatalf("GET while serving: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		cancel()
		t.Fatalf("read response body: %v", readErr)
	}
	if closeErr != nil {
		cancel()
		t.Fatalf("close response body: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		cancel()
		t.Fatalf("response = %d %q, want 200 %q", resp.StatusCode, body, "ok")
	}

	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("runWith() error = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runWith() did not finish graceful shutdown")
	}

	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
	if !app.draining.Load() {
		t.Fatal("SetDraining() was not called")
	}
	if !shutdownCalled.Load() {
		t.Fatal("http.Server.Shutdown() was not called")
	}
}

func TestRunPropagatesShutdownAndCloseErrors(t *testing.T) {
	events := &eventLog{}
	listener := newStubListener()
	shutdownErr := errors.New("shutdown deadline exceeded")
	closeErr := errors.New("close failed")
	server := newFakeHTTPServer(events, nil)
	server.shutdownErr = shutdownErr
	server.closeErr = closeErr
	deps := defaultRunDependencies()
	deps.listen = func(string, string) (net.Listener, error) { return listener, nil }
	deps.newServer = func(string, http.Handler) httpServer { return server }
	deps.wait = func(time.Duration) {}
	deps.logf = func(string, ...any) {}

	app := &fakeApp{events: events}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- runWith(ctx, config.Config{
			Host:            "127.0.0.1",
			Port:            8080,
			ShutdownTimeout: time.Second,
		}, app, deps)
	}()

	select {
	case <-server.started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not start")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, shutdownErr) {
			t.Fatalf("runWith() error = %v, want shutdown error", err)
		}
		if !errors.Is(err, closeErr) {
			t.Fatalf("runWith() error = %v, want close error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runWith() did not finish")
	}
	if server.closeCalls.Load() != 1 {
		t.Fatalf("Close() calls = %d, want 1", server.closeCalls.Load())
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDefaultServerUsesBodyReadTimeout(t *testing.T) {
	deps := defaultRunDependencies()
	server, ok := deps.newServer("127.0.0.1:0", http.NotFoundHandler()).(*http.Server)
	if !ok {
		t.Fatal("default server is not *http.Server")
	}
	if server.ReadTimeout != 90*time.Second || config.DefaultBodyReadTimeout != 90*time.Second {
		t.Fatalf("ReadTimeout = %s, want 90s", server.ReadTimeout)
	}
	if server.ReadHeaderTimeout <= 0 {
		t.Fatal("ReadHeaderTimeout must remain enabled")
	}
}
