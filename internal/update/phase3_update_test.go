package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeAgent struct {
	status AgentStatus
}

func (f fakeAgent) Status(context.Context) (AgentStatus, error) { return f.status, nil }
func (f fakeAgent) Apply(context.Context, ApplyRequest) (ApplyResponse, error) {
	return ApplyResponse{JobID: "agent-job"}, nil
}

func TestCoordinatorMonitorSuccessClearsMaintenanceAndRunning(t *testing.T) {
	coordinator := &Coordinator{Agent: fakeAgent{status: AgentStatus{Available: true, State: "succeeded", JobID: "agent-job"}}}
	coordinator.Job = &Job{JobID: "update-job", AgentJobID: "agent-job", State: "running"}
	coordinator.Maintenance.Store(true)
	coordinator.Running.Store(true)
	coordinator.monitor("update-job", "agent-job")
	job := coordinator.Snapshot()
	if job == nil || job.State != "succeeded" {
		t.Fatalf("job = %+v", job)
	}
	if coordinator.Maintenance.Load() || coordinator.Running.Load() {
		t.Fatalf("success left flags stuck: maintenance=%v running=%v", coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
}

func TestHTTPAgentClientRejectsInvalidEndpointAndOversizedResponse(t *testing.T) {
	for _, endpoint := range []string{"ftp://127.0.0.1:1", "http://user:pass@127.0.0.1:1", "://bad"} {
		if _, err := NewHTTPAgentClient(endpoint, "token").Status(context.Background()); err == nil {
			t.Fatalf("endpoint %q unexpectedly accepted", endpoint)
		}
	}
	oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"` + strings.Repeat("x", maxAgentResponseBytes+64) + `"}`))
	}))
	defer oversized.Close()
	if _, err := NewHTTPAgentClient(oversized.URL, "").Status(context.Background()); err == nil {
		t.Fatal("oversized updater response unexpectedly accepted")
	}
}
