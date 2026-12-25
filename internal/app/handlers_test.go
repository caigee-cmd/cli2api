package app

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/buildinfo"
	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/update"
)

type durableStatusAgent struct{ status update.AgentStatus }

func (a durableStatusAgent) Status(context.Context) (update.AgentStatus, error) {
	return a.status, nil
}

func (durableStatusAgent) Apply(context.Context, update.ApplyRequest) (update.ApplyResponse, error) {
	return update.ApplyResponse{}, nil
}

func TestNewUpdateCoordinatorBlocksTrafficAndAllowsProbeDuringHostHealthCheck(t *testing.T) {
	previousVersion := buildinfo.Version
	buildinfo.Version = "v0.8.20"
	t.Cleanup(func() { buildinfo.Version = previousVersion })

	agent := durableStatusAgent{status: update.AgentStatus{
		Available: true, State: "recreating", JobID: "host-job",
		BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db",
	}}
	coordinator := (&App{Cfg: config.Config{DataDir: t.TempDir()}}).newUpdateCoordinator(nil, agent)
	t.Cleanup(coordinator.Close)

	if !coordinator.Maintenance.Load() || !coordinator.UpdateProbe.Load() || !coordinator.Running.Load() {
		t.Fatalf("startup health-check flags = maintenance:%v probe:%v running:%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
	job := coordinator.Snapshot()
	if job == nil || job.AgentJobID != "host-job" || job.State != "recreating" {
		t.Fatalf("restored job = %+v", job)
	}
}
