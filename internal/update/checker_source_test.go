package update

import (
	"context"
	"testing"
)

type switchableReleaseSource struct {
	repo     string
	releases map[string][]Release
}

func (s *switchableReleaseSource) SetRepo(repo string) bool {
	changed := s.repo != repo
	s.repo = repo
	return changed
}

func (s *switchableReleaseSource) ListReleases(context.Context) ([]Release, error) {
	return s.releases[s.repo], nil
}

func TestCheckerInvalidatesCacheWhenRepositoryChanges(t *testing.T) {
	source := &switchableReleaseSource{
		repo: "caigee-cmd/cli2api",
		releases: map[string][]Release{
			"caigee-cmd/cli2api": {{TagName: "v0.2.2"}},
			"guyu233/cli2api":    {{TagName: "v0.3.0"}},
		},
	}
	checker := NewChecker("v0.2.1", source)
	first, err := checker.Check(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if first.NextVersion != "v0.2.2" {
		t.Fatalf("first next = %q", first.NextVersion)
	}
	checker.SetRepository("guyu233/cli2api")
	second, err := checker.Check(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Cached || second.NextVersion != "v0.3.0" {
		t.Fatalf("second info = %+v", second)
	}
}
