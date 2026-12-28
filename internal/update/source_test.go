package update

import "testing"

func TestUpdateSourceMappingIsClosedAndCanonical(t *testing.T) {
	upstream, err := UpdateSourceInfoFor("upstream")
	if err != nil {
		t.Fatal(err)
	}
	if upstream.GitHubRepository != "caigee-cmd/cli2api" || upstream.ImageRepository != "ghcr.io/caigee-cmd/cli2api" {
		t.Fatalf("upstream = %+v", upstream)
	}
	fork, err := UpdateSourceInfoFor("guyu")
	if err != nil {
		t.Fatal(err)
	}
	if fork.ID != UpdateSourceFork || fork.GitHubRepository != "guyu233/cli2api" || fork.ImageRepository != "ghcr.io/guyu233/cli2api" {
		t.Fatalf("fork = %+v", fork)
	}
	if _, err := UpdateSourceInfoFor("https://example.com/repo"); err == nil {
		t.Fatal("arbitrary source unexpectedly accepted")
	}
	if got := len(SupportedUpdateSources()); got != 2 {
		t.Fatalf("source count = %d", got)
	}
}
