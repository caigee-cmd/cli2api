package update

import "testing"

func TestSelectNextReleaseTargetsLatestStableVersion(t *testing.T) {
	releases := []Release{
		{TagName: "v0.2.4"},
		{TagName: "v0.2.2"},
		{TagName: "v0.2.3", Prerelease: true},
		{TagName: "v0.2.1"},
		{TagName: "v0.3.0", Draft: true},
	}

	next, ok := SelectNextRelease("v0.2.1", releases)
	if !ok {
		t.Fatal("expected a next release")
	}
	if next.TagName != "v0.2.4" {
		t.Fatalf("next release = %q, want v0.2.4", next.TagName)
	}
}

func TestSelectLatestReleaseUsesFixedBuildMarkerAcrossRepeatedRefreshes(t *testing.T) {
	const currentCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const nextCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	release := Release{
		TagName:         "v0.8.19",
		TargetCommitish: currentCommit,
		PublishedAt:     "2026-12-22T10:00:00Z",
		Body:            "notes\n<!-- cli2api-build-sha: " + nextCommit + " -->\n",
	}
	next, ok, same := SelectLatestRelease("v0.8.19", currentCommit, "2026-12-23T10:00:00Z", []Release{release})
	if !ok || !same || next.TagName != "v0.8.19" {
		t.Fatalf("marked rebuild not selected: ok=%v same=%v release=%+v", ok, same, next)
	}
	if _, ok, same := SelectLatestRelease("v0.8.19", nextCommit, "2026-12-24T10:00:00Z", []Release{release}); ok || same {
		t.Fatal("already-running marked build must not be offered again")
	}
}
func TestSelectLatestReleaseDoesNotDowngradeNewerFixedBuild(t *testing.T) {
	const oldCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const newCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	release := Release{
		TagName:     "v0.8.19",
		PublishedAt: "2026-12-22T10:00:00Z",
		Body: "notes\n<!-- cli2api-build-sha: " + oldCommit + " -->\n" +
			"<!-- cli2api-build-time: 2026-12-22T10:00:00Z -->\n",
	}
	if _, ok, same := SelectLatestRelease("v0.8.19", newCommit, "2026-12-23T10:00:00Z", []Release{release}); ok || same {
		t.Fatal("older fixed-version rebuild must not downgrade a newer local build")
	}
	release.Body = "notes\n<!-- cli2api-build-sha: " + oldCommit + " -->\n" +
		"<!-- cli2api-build-time: 2026-12-24T10:00:00Z -->\n"
	if _, ok, same := SelectLatestRelease("v0.8.19", newCommit, "2026-12-23T10:00:00Z", []Release{release}); !ok || !same {
		t.Fatal("newer fixed-version rebuild must still be offered")
	}
}
func TestSelectLatestReleaseRefreshesFixedVersionOnlyWhenCommitChanges(t *testing.T) {
	releases := []Release{{
		TagName:         "v0.8.19",
		TargetCommitish: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		PublishedAt:     "2026-12-22T04:30:00Z",
	}}
	next, ok, same := SelectLatestRelease("v0.8.19", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "2026-12-22T04:00:00Z", releases)
	if !ok || !same || next.TagName != "v0.8.19" {
		t.Fatalf("different commit = %+v ok=%v same=%v", next, ok, same)
	}
	if _, ok, same := SelectLatestRelease("v0.8.19", "aaaaaaaa", "2026-12-22T04:00:00Z", releases); ok || same {
		t.Fatal("matching commit must not be offered as an update")
	}
	releases[0].TargetCommitish = "cccccccccccccccccccccccccccccccccccccccc"
	releases[0].PublishedAt = "2026-12-22T03:30:00Z"
	if _, ok, same := SelectLatestRelease("v0.8.19", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "2026-12-22T04:00:00Z", releases); ok || same {
		t.Fatal("older fixed-version release must not be offered as an update")
	}
}

func TestSelectLatestReleaseStillPrefersNewerSemver(t *testing.T) {
	releases := []Release{
		{TagName: "v0.8.19", TargetCommitish: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{TagName: "v0.8.20", TargetCommitish: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	}
	next, ok, same := SelectLatestRelease("v0.8.19", "aaaaaaaa", "2026-12-22T04:00:00Z", releases)
	if !ok || same || next.TagName != "v0.8.20" {
		t.Fatalf("newer semver = %+v ok=%v same=%v", next, ok, same)
	}
}

func TestSelectNextReleaseSkipsOlderVersions(t *testing.T) {
	releases := []Release{{TagName: "v0.1.9"}, {TagName: "v0.2.1"}, {TagName: "v0.2.2"}}

	if _, ok := SelectNextRelease("v0.2.2", releases); ok {
		t.Fatal("no release is newer than v0.2.2")
	}
}

func TestUpgradePathListsIntermediateStableVersions(t *testing.T) {
	releases := []Release{
		{TagName: "v0.2.3"},
		{TagName: "v0.2.2"},
		{TagName: "v0.2.4"},
		{TagName: "v0.2.3-rc1"},
		{TagName: "v0.1.9"},
	}

	path := UpgradePath("v0.2.1", "v0.2.4", releases)
	if len(path) != 2 || path[0] != "v0.2.2" || path[1] != "v0.2.3" {
		t.Fatalf("path = %v, want [v0.2.2 v0.2.3]", path)
	}
	if path := UpgradePath("v0.2.3", "v0.2.4", releases); path != nil {
		t.Fatalf("adjacent path = %v, want nil", path)
	}
	if path := UpgradePath("dev", "v0.2.4", releases); path != nil {
		t.Fatalf("development path = %v, want nil", path)
	}
}

func TestSelectRecentReleasesKeepsCurrentAndBoundsHistory(t *testing.T) {
	releases := []Release{
		{TagName: "v0.3.0", Body: "latest"},
		{TagName: "v0.2.9", Body: "skip-2"},
		{TagName: "v0.2.8", Body: "skip-1"},
		{TagName: "v0.2.7", Body: "current"},
		{TagName: "v0.2.6", Body: "prev-1"},
		{TagName: "v0.2.5", Body: "prev-2"},
		{TagName: "v0.2.4", Body: "prev-3"},
		{TagName: "v0.2.3", Body: "older"},
		{TagName: "v0.2.2", Prerelease: true},
	}
	recent := SelectRecentReleases("v0.2.7", releases, 8)
	if len(recent) != 8 {
		t.Fatalf("recent len = %d, want 8", len(recent))
	}
	if recent[0].TagName != "v0.3.0" || recent[1].TagName != "v0.2.9" || recent[3].TagName != "v0.2.7" || recent[7].TagName != "v0.2.3" {
		t.Fatalf("recent = %+v", recent)
	}
	if capped := SelectRecentReleases("v0.2.7", releases, 4); len(capped) != 4 || capped[0].TagName != "v0.3.0" || capped[1].TagName != "v0.2.7" || capped[2].TagName != "v0.2.6" {
		t.Fatalf("capped = %+v", capped)
	}
}

func TestSelectPreviousReleasesListsNewerFirst(t *testing.T) {
	releases := []Release{
		{TagName: "v0.2.1"},
		{TagName: "v0.2.3"},
		{TagName: "v0.2.2"},
		{TagName: "v0.2.0", Prerelease: true},
		{TagName: "v0.2.4"},
	}
	previous := SelectPreviousReleases("v0.2.4", releases, 3)
	if len(previous) != 3 || previous[0].TagName != "v0.2.3" || previous[1].TagName != "v0.2.2" || previous[2].TagName != "v0.2.1" {
		t.Fatalf("previous = %+v", previous)
	}
}

func TestSelectNextReleaseRejectsDevelopmentVersion(t *testing.T) {
	if _, ok := SelectNextRelease("dev", []Release{{TagName: "v0.2.2"}}); ok {
		t.Fatal("development builds must not be managed")
	}
}

func TestParseVersionRequiresStableSemver(t *testing.T) {
	for _, input := range []string{"", "latest", "v0.2", "v0.2.1-rc1", "0.2.1.4"} {
		if _, err := ParseVersion(input); err == nil {
			t.Fatalf("ParseVersion(%q) unexpectedly succeeded", input)
		}
	}
	for _, input := range []string{"v0.2.1", "0.2.1", "v10.20.30"} {
		if _, err := ParseVersion(input); err != nil {
			t.Fatalf("ParseVersion(%q): %v", input, err)
		}
	}
}
