package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/app"
	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/joho/godotenv"
)

func main() {
	_ = godotenv.Load()
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	transport.TuneDefaultTransport()
	application := app.New(cfg)
	defer application.Close()
	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           application.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		log.Printf("cli2api listening on http://%s", addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("http server failed: %v", err)
			stop()
		}
	}()
	<-ctx.Done()
	// Flip readiness first so probes/LBs stop sending new traffic, wait for
	// that 503 to propagate, then stop accepting and drain in-flight SSE.
	// ShutdownTimeout defaults to 5m so a long generation is not cut off by
	// the former hard-coded 10s window.
	application.SetDraining()
	if cfg.ReadyDrainDelay > 0 {
		log.Printf("cli2api readiness draining for %s", cfg.ReadyDrainDelay)
		time.Sleep(cfg.ReadyDrainDelay)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	log.Printf("cli2api draining for up to %s", cfg.ShutdownTimeout)
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("http shutdown failed: %v; closing connections", err)
		_ = httpServer.Close()
	}
}
