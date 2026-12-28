package update

import (
	"context"
	"testing"
)

type releaseSourceStub struct {
	releases []Release
	err      error
	calls    int
}

func (s *releaseSourceStub) ListReleases(context.Context) ([]Release, error) {
	s.calls++
	return s.releases, s.err
}

func TestCheckerTargetsLatestReleaseAndReportsSkippedVersions(t *testing.T) {
	source := &releaseSourceStub{releases: []Release{
		{TagName: "v0.2.4", Name: "latest"},
		{TagName: "v0.2.2", Name: "next"},
		{TagName: "v0.2.3", Name: "middle"},
	}}
	checker := NewChecker("v0.2.1", source)

	info, err := checker.Check(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Managed || !info.HasUpdate || info.NextVersion != "v0.2.4" {
		t.Fatalf("info = %+v", info)
	}
	if len(info.SkippedVersions) != 2 || info.SkippedVersions[0] != "v0.2.2" || info.SkippedVersions[1] != "v0.2.3" {
		t.Fatalf("skipped = %v", info.SkippedVersions)
	}
	if info.Release == nil || info.Release.Name != "latest" {
		t.Fatalf("release = %+v", info.Release)
	}
	if len(info.RecentReleases) != 4 || info.RecentReleases[0].TagName != "v0.2.4" || info.RecentReleases[3].TagName != "v0.2.1" {
		t.Fatalf("recent = %+v", info.RecentReleases)
	}
}

func TestCheckerUsesCurrentCommitForFixedVersionRefresh(t *testing.T) {
	source := &releaseSourceStub{releases: []Release{{
		TagName:         "v0.8.19",
		TargetCommitish: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		PublishedAt:     "2026-12-22T04:30:00Z",
	}}}
	checker := NewChecker("v0.8.19", source, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-12-22T04:00:00Z")
	info, err := checker.Check(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasUpdate || !info.SameVersion || info.NextVersion != "v0.8.19" {
		t.Fatalf("info = %+v", info)
	}
}

func TestCheckerDisablesDevelopmentBuilds(t *testing.T) {
	source := &releaseSourceStub{releases: []Release{{TagName: "v0.2.2"}}}
	checker := NewChecker("dev", source)

	info, err := checker.Check(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if info.Managed || info.HasUpdate || source.calls != 0 {
		t.Fatalf("info=%+v calls=%d", info, source.calls)
	}
}

func TestCheckerForceCheckDoesNotUseStaleRelease(t *testing.T) {
	source := &releaseSourceStub{releases: []Release{{TagName: "v0.2.2"}}}
	checker := NewChecker("v0.2.1", source)
	if _, err := checker.Check(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	source.err = context.DeadlineExceeded
	if _, err := checker.Check(context.Background(), true); err == nil {
		t.Fatal("forced update check unexpectedly used stale cache")
	}
}
