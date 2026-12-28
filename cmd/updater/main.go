package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
	"github.com/caigee-cmd/cli2api/internal/updater"
)

func main() {
	var socketPath string
	var listenAddress string
	var authToken string
	var authTokenFile string
	var statusFile string
	var composeFile string
	var envFile string
	var serviceName string
	var containerName string
	var imageRepository string
	var githubRepository string
	var source string
	var healthURL string
	var healthTimeout time.Duration
	var preflight bool
	flag.StringVar(&socketPath, "socket", "/run/cli2api-updater/updater.sock", "Unix socket path")
	flag.StringVar(&listenAddress, "listen", "", "loopback TCP listen address")
	flag.StringVar(&authToken, "auth-token", "", "Bearer token required for TCP mode")
	flag.StringVar(&authTokenFile, "auth-token-file", "", "file containing the TCP Bearer token")
	flag.StringVar(&statusFile, "status-file", "/var/lib/cli2api-updater/status.json", "persistent updater status")
	flag.StringVar(&composeFile, "compose-file", "", "absolute docker-compose.yml path")
	flag.StringVar(&envFile, "env-file", "", "absolute Compose env file path")
	flag.StringVar(&serviceName, "service", "qoder-api-proxy", "Compose service name")
	flag.StringVar(&containerName, "container", "qoder-api-proxy", "container name")
	flag.StringVar(&imageRepository, "image-repository", "ghcr.io/caigee-cmd/cli2api", "allowed image repository")
	flag.StringVar(&githubRepository, "github-repository", "caigee-cmd/cli2api", "GitHub release repository owner/name")
	flag.StringVar(&source, "source", "upstream", "default managed update source")
	flag.StringVar(&healthURL, "readiness-url", "http://127.0.0.1:3010/ready", "service readiness URL")
	flag.StringVar(&healthURL, "health-url", "http://127.0.0.1:3010/ready", "deprecated alias for --readiness-url")
	flag.DurationVar(&healthTimeout, "health-timeout", 120*time.Second, "versioned health-check timeout")
	flag.BoolVar(&preflight, "preflight", false, "run host safety preflight checks and exit")
	flag.Parse()
	if _, err := control.NormalizeUpdateSource(source); err != nil {
		log.Fatal(err)
	}
	if strings.TrimSpace(authToken) == "" && strings.TrimSpace(authTokenFile) != "" {
		data, err := os.ReadFile(authTokenFile)
		if err != nil {
			log.Fatal(err)
		}
		authToken = strings.TrimSpace(string(data))
	}

	if preflight {
		report, err := updater.RunPreflight(context.Background(), updater.PreflightConfig{
			EnvFile: envFile, ComposeFile: composeFile, ContainerName: containerName,
			UpdaterListen: listenAddress,
		})
		_, _ = os.Stdout.WriteString(report.String())
		if err != nil {
			log.Fatal(err)
		}
		return
	}

	hostBinary, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	executor := updater.NewExecutor(updater.ExecutorConfig{
		ComposeFile: composeFile, EnvFile: envFile, ServiceName: serviceName,
		ContainerName: containerName, ImageRepository: imageRepository, GitHubRepo: githubRepository, Source: source, HealthURL: healthURL,
		HealthTimeout: healthTimeout, HostBinaryPath: hostBinary,
		GitHubToken: strings.TrimSpace(os.Getenv("UPDATE_GITHUB_TOKEN")),
	})
	service := updater.NewService(updater.Config{
		SocketPath: socketPath, ListenAddress: listenAddress, AuthToken: authToken, StatusFile: statusFile, Source: source,
	}, executor)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := service.Serve(ctx); err != nil {
		log.Fatal(err)
	}
}
