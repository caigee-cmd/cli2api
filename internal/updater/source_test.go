package updater

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

func TestServicePersistsSourceSelection(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status.json")
	service := NewService(Config{StatusFile: statusFile, Source: control.UpdateSourceUpstream}, blockingApplier{})

	request := httptest.NewRequest(http.MethodPut, "/v1/source", bytes.NewReader([]byte(`{"source":"fork"}`)))
	response := httptest.NewRecorder()
	service.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("source update status = %d body=%s", response.Code, response.Body.String())
	}
	var updated control.AgentStatus
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Source != control.UpdateSourceFork || updated.GitHubRepository != "guyu233/cli2api" || updated.ImageRepository != "ghcr.io/guyu233/cli2api" {
		t.Fatalf("updated status = %+v", updated)
	}

	reloaded := NewService(Config{StatusFile: statusFile, Source: control.UpdateSourceUpstream}, blockingApplier{})
	statusRequest := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	statusResponse := httptest.NewRecorder()
	reloaded.Handler().ServeHTTP(statusResponse, statusRequest)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("status = %d", statusResponse.Code)
	}
	var status control.AgentStatus
	if err := json.Unmarshal(statusResponse.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Source != control.UpdateSourceFork || !status.SourceConfigurable {
		t.Fatalf("status = %+v", status)
	}

	invalid := httptest.NewRecorder()
	service.Handler().ServeHTTP(invalid, httptest.NewRequest(http.MethodPut, "/v1/source", bytes.NewReader([]byte(`{"source":"https://example.com/repo"}`))))
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid source status = %d body=%s", invalid.Code, invalid.Body.String())
	}
}

func TestExecutorResolvesSourceRepositories(t *testing.T) {
	executor := NewExecutor(ExecutorConfig{})
	image, github, err := executor.repositoryForSource(control.UpdateSourceFork)
	if err != nil {
		t.Fatal(err)
	}
	if image != "ghcr.io/guyu233/cli2api" || github != "guyu233/cli2api" {
		t.Fatalf("fork repositories = %q %q", image, github)
	}
	image, github, err = executor.repositoryForSource(control.UpdateSourceUpstream)
	if err != nil {
		t.Fatal(err)
	}
	if image != "ghcr.io/caigee-cmd/cli2api" || github != "caigee-cmd/cli2api" {
		t.Fatalf("upstream repositories = %q %q", image, github)
	}
}
