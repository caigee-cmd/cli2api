package update

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

type sourceAgentStub struct {
	status AgentStatus
}

func (a *sourceAgentStub) Status(context.Context) (AgentStatus, error) {
	return a.status, nil
}

func (a *sourceAgentStub) Apply(context.Context, ApplyRequest) (ApplyResponse, error) {
	return ApplyResponse{JobID: "job"}, nil
}

func (a *sourceAgentStub) SetSource(_ context.Context, source string) (AgentStatus, error) {
	info, err := UpdateSourceInfoFor(source)
	if err != nil {
		return AgentStatus{}, err
	}
	a.status.Source = info.ID
	a.status.GitHubRepository = info.GitHubRepository
	a.status.ImageRepository = info.ImageRepository
	a.status.SourceConfigurable = true
	return a.status, nil
}

type sourceCheckerStub struct {
	info Info
	repo string
}

func (c *sourceCheckerStub) Check(context.Context, bool) (Info, error) { return c.info, nil }
func (c *sourceCheckerStub) SetRepository(repo string)                 { c.repo = repo }

func TestCoordinatorSourceSelectionUpdatesCheckerAndStatus(t *testing.T) {
	checker := &sourceCheckerStub{info: Info{CurrentVersion: "v0.8.19", Managed: true}}
	agent := &sourceAgentStub{status: AgentStatus{ProtocolVersion: AgentProtocolVersion, Available: true, State: "idle", Source: UpdateSourceUpstream}}
	coordinator := &Coordinator{Checker: checker, Agent: agent}

	request := httptest.NewRequest(http.MethodPut, "/api/system/update/source", bytes.NewReader([]byte(`{"source":"fork"}`)))
	response := httptest.NewRecorder()
	coordinator.HandleSource(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("source update status = %d body=%s", response.Code, response.Body.String())
	}
	if agent.status.Source != UpdateSourceFork || checker.repo != "guyu233/cli2api" {
		t.Fatalf("agent=%+v checker repo=%q", agent.status, checker.repo)
	}

	infoRequest := httptest.NewRequest(http.MethodGet, "/api/system/update", nil)
	infoResponse := httptest.NewRecorder()
	coordinator.HandleInfo(infoResponse, infoRequest)
	if infoResponse.Code != http.StatusOK {
		t.Fatalf("info status = %d body=%s", infoResponse.Code, infoResponse.Body.String())
	}
	if !bytes.Contains(infoResponse.Body.Bytes(), []byte(`"source":"fork"`)) || !bytes.Contains(infoResponse.Body.Bytes(), []byte(`"github_repository":"guyu233/cli2api"`)) {
		t.Fatalf("info = %s", infoResponse.Body.String())
	}
}
