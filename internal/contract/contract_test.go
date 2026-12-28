package contract_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGatewayPathsFrozen(t *testing.T) {
	root := moduleRoot(t)
	router := read(t, filepath.Join(root, "internal", "server", "router.go"))
	for _, needle := range []string{
		"endpoint.ModelsPath",
		"endpoint.ChatCompletionsPath",
		"endpoint.MessagesPath",
		"endpoint.ResponsesPath",
		"endpoint.EmbeddingsPath",
		"endpoint.GeminiModelsPath",
	} {
		if !strings.Contains(router, needle) {
			t.Fatalf("router missing %s", needle)
		}
	}
}

// TestContractDocListsEveryFrozenGatewayRoute keeps the published contract in
// step with the routes the router actually registers. The behavior itself is
// covered by the live request tests in routes_contract_test.go.
func TestContractDocListsEveryFrozenGatewayRoute(t *testing.T) {
	root := moduleRoot(t)
	doc := read(t, filepath.Join(root, "docs", "CONTRACT.md"))
	for _, needle := range []string{
		"`/v1/models`",
		"`/v1/chat/completions`",
		"`/v1/messages`",
		"`/v1/responses`",
		"`/v1/embeddings`",
		"`/v1beta/models`",
		"`/v1beta/models/{model}:generateContent`",
		"`/v1beta/models/{model}:streamGenerateContent`",
		"completion_rate",
	} {
		if !strings.Contains(doc, needle) {
			t.Fatalf("CONTRACT.md missing %s", needle)
		}
	}
}

func TestContractDocExists(t *testing.T) {
	root := moduleRoot(t)
	if _, err := os.Stat(filepath.Join(root, "docs", "CONTRACT.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs", "v2-trichrome.md")); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleAPIVersionDocumented(t *testing.T) {
	root := moduleRoot(t)
	doc := read(t, filepath.Join(root, "docs", "CONTRACT.md"))
	for _, needle := range []string{"/api/v1/*", "X-CLI2API-API-Version: 1", "legacy `/api/*`"} {
		if !strings.Contains(doc, needle) {
			t.Fatalf("CONTRACT.md missing %s", needle)
		}
	}
	versioning := read(t, filepath.Join(root, "internal", "server", "api_version.go"))
	if !strings.Contains(versioning, "endpoint.ConsoleAPIVersionPrefix") || !strings.Contains(versioning, "endpoint.ConsoleAPIVersionHeader") {
		t.Fatal("server version negotiation is not wired to the frozen endpoint constants")
	}
}

func TestEngineEnvDocumented(t *testing.T) {
	root := moduleRoot(t)
	doc := read(t, filepath.Join(root, "docs", "CONTRACT.md"))
	for _, needle := range []string{"CLI2API_ENGINE", "CLI2API_ENGINE_PCT", "custom-api-v1", "provider-spec-v1"} {
		if !strings.Contains(doc, needle) {
			t.Fatalf("CONTRACT.md missing %s", needle)
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
