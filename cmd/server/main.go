package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/app"
	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/joho/godotenv"
)

const dotEnvPath = ".env"

type lifecycleApp interface {
	Handler() http.Handler
	SetDraining()
}

type httpServer interface {
	Serve(net.Listener) error
	Shutdown(context.Context) error
	Close() error
}

type runDependencies struct {
	listen    func(network, address string) (net.Listener, error)
	newServer func(address string, handler http.Handler) httpServer
	wait      func(time.Duration)
	logf      func(format string, args ...any)
}

func defaultRunDependencies() runDependencies {
	return runDependencies{
		listen: net.Listen,
		newServer: func(address string, handler http.Handler) httpServer {
			return &http.Server{
				Addr:              address,
				Handler:           handler,
				ReadHeaderTimeout: 10 * time.Second,
				ReadTimeout:       config.DefaultBodyReadTimeout,
				IdleTimeout:       120 * time.Second,
			}
		},
		wait: time.Sleep,
		logf: log.Printf,
	}
}

func main() {
	if err := runMain(); err != nil {
		log.Printf("cli2api: %v", err)
		os.Exit(1)
	}
}

func runMain() (err error) {
	if err := loadDotEnv(dotEnvPath); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	transport.TuneDefaultTransport()

	application, err := app.Open(cfg)
	if err != nil {
		return fmt.Errorf("open application: %w", err)
	}
	defer func() {
		// Set draining before closing process resources: deferred calls run LIFO,
		// so both must live in one closure to guarantee readiness flips first.
		application.SetDraining()
		if closeErr := application.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close application: %w", closeErr))
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return run(ctx, cfg, application)
}

// loadDotEnv loads the optional .env file. A missing file is expected and is
// ignored; every other failure (including parse and permission errors) must
// stop startup so a malformed deployment file cannot be silently skipped.
func loadDotEnv(path string) error {
	if err := godotenv.Load(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("load %s: %w", path, err)
	}
	return nil
}

// run owns the HTTP listener and server lifecycle for an already constructed
// application. It returns nil only after a context-triggered graceful shutdown
// completes. Listener, Serve, Shutdown, and Close failures are returned so main
// can exit non-zero instead of treating a failed server as a clean stop.
func run(ctx context.Context, cfg config.Config, application lifecycleApp) error {
	return runWith(ctx, cfg, application, defaultRunDependencies())
}

func runWith(ctx context.Context, cfg config.Config, application lifecycleApp, deps runDependencies) error {
	if application == nil {
		return errors.New("application is nil")
	}
	if ctx == nil {
		return errors.New("context is nil")
	}

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	listener, err := deps.listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	defer func() { _ = listener.Close() }()

	server := deps.newServer(addr, application.Handler())
	if server == nil {
		return errors.New("http server factory returned nil")
	}
	if httpServer, ok := server.(*http.Server); ok && cfg.BodyReadTimeout > 0 {
		// Bound ingress (headers + request body) without imposing a total
		// deadline on streaming responses; net/http clears the read deadline
		// once the request has been read, before invoking the handler.
		httpServer.ReadTimeout = cfg.BodyReadTimeout
	}

	serveErr := make(chan error, 1)
	go func() {
		err := server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			err = fmt.Errorf("http server: %w", err)
		}
		serveErr <- err
	}()
	deps.logf("cli2api listening on http://%s", addr)

	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return errors.New("http server stopped unexpectedly")
		}
		return err
	}

	// Flip readiness first so probes/LBs stop sending new traffic, wait for
	// that 503 to propagate, then stop accepting and drain in-flight SSE.
	// ShutdownTimeout defaults to 5m so a long generation is not cut off by
	// the former hard-coded 10s window.
	application.SetDraining()
	if cfg.ReadyDrainDelay > 0 {
		deps.logf("cli2api readiness draining for %s", cfg.ReadyDrainDelay)
		deps.wait(cfg.ReadyDrainDelay)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	deps.logf("cli2api draining for up to %s", cfg.ShutdownTimeout)
	shutdownErr := server.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		deps.logf("http shutdown failed: %v; closing connections", shutdownErr)
		closeErr := server.Close()
		shutdownErr = fmt.Errorf("http shutdown: %w", shutdownErr)
		if closeErr != nil {
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("close http server: %w", closeErr))
		}
	}

	serveResult := <-serveErr
	if serveResult != nil && !errors.Is(serveResult, http.ErrServerClosed) {
		shutdownErr = errors.Join(shutdownErr, serveResult)
	}
	return shutdownErr
}
