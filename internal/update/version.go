package update

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Version struct {
	Major int
	Minor int
	Patch int
}

func ParseVersion(value string) (Version, error) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return Version{}, fmt.Errorf("version must be x.y.z")
	}
	values := [3]int{}
	for index, part := range parts {
		if part == "" {
			return Version{}, fmt.Errorf("version must be x.y.z")
		}
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 || strconv.Itoa(number) != part {
			return Version{}, fmt.Errorf("invalid stable version %q", value)
		}
		values[index] = number
	}
	return Version{Major: values[0], Minor: values[1], Patch: values[2]}, nil
}

func (v Version) String() string {
	return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
}

func (v Version) Compare(other Version) int {
	left := [3]int{v.Major, v.Minor, v.Patch}
	right := [3]int{other.Major, other.Minor, other.Patch}
	for index := range left {
		if left[index] < right[index] {
			return -1
		}
		if left[index] > right[index] {
			return 1
		}
	}
	return 0
}

type Release struct {
	TagName         string `json:"tag_name"`
	Name            string `json:"name"`
	Body            string `json:"body"`
	TargetCommitish string `json:"target_commitish"`
	PublishedAt     string `json:"published_at"`
	HTMLURL         string `json:"html_url"`
	Draft           bool   `json:"draft"`
	Prerelease      bool   `json:"prerelease"`
}

// SelectLatestRelease returns the highest stable release that is either newer
// than current or the same version built from a different commit. Same-version
// selection is required by fixed-version downstream releases: the tag may be
// force-updated after new fixes while the user-visible version stays stable.
func SelectLatestRelease(current, currentCommit, currentBuildTime string, releases []Release) (Release, bool, bool) {
	currentVersion, err := ParseVersion(current)
	if err != nil {
		return Release{}, false, false
	}
	var latest Release
	var latestVersion Version
	found := false
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		version, err := ParseVersion(release.TagName)
		if err != nil || version.Compare(currentVersion) < 0 {
			continue
		}
		if !found || version.Compare(latestVersion) > 0 {
			release.TagName = version.String()
			latest = release
			latestVersion = version
			found = true
		}
	}
	if !found {
		return Release{}, false, false
	}
	if latestVersion.Compare(currentVersion) > 0 {
		return latest, true, false
	}
	// Fixed-version rebuilds keep the same tag and published_at, so the release
	// body carries an explicit build marker. It is written only after the new
	// image and updater assets are ready. Legacy releases without a marker fall
	// back to target_commitish/published_at.
	if markedCommit := releaseMarker(latest.Body, releaseBuildSHAComment); validReleaseCommit(markedCommit) {
		if sameReleaseCommit(currentCommit, markedCommit) {
			return Release{}, false, false
		}
		// A fixed-version refresh can keep the same tag and published_at.
		// When both sides carry an explicit build time, never offer an older
		// rebuild as an "update" (which would downgrade a newer local build).
		markedTime := releaseMarker(latest.Body, releaseBuildTimeComment)
		if validReleaseCommit(markedCommit) && releaseMarkerTimeValid(markedTime) && releaseMarkerTimeValid(currentBuildTime) && !releaseIsNewerThanBuild(markedTime, currentBuildTime) {
			return Release{}, false, false
		}
		return latest, true, true
	}
	if sameReleaseCommit(currentCommit, latest.TargetCommitish) {
		return Release{}, false, false
	}
	if validReleaseCommit(latest.TargetCommitish) && releaseIsNewerThanBuild(latest.PublishedAt, currentBuildTime) {
		return latest, true, true
	}
	return Release{}, false, false
}

const (
	releaseBuildSHAComment      = "<!-- cli2api-build-sha:"
	releaseBuildTimeComment     = "<!-- cli2api-build-time:"
	releaseMinCompatibleComment = "<!-- cli2api-min-compatible-version:"
)

// ReleaseMinimumCompatibleVersion returns the credential/schema compatibility
// floor declared by a release body. An absent marker means no floor was
// declared; a present but malformed marker is rejected fail-closed.
func ReleaseMinimumCompatibleVersion(release Release) (string, error) {
	raw := releaseMarker(release.Body, releaseMinCompatibleComment)
	if raw == "" {
		return "", nil
	}
	version, err := ParseVersion(raw)
	if err != nil {
		return "", fmt.Errorf("invalid release minimum compatible version %q", raw)
	}
	return version.String(), nil
}

func releaseMarkerTimeValid(value string) bool {
	_, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	return err == nil
}

func releaseMarker(body, prefix string) string {
	start := strings.Index(body, prefix)
	if start < 0 {
		return ""
	}
	value := body[start+len(prefix):]
	if end := strings.Index(value, "-->"); end >= 0 {
		value = value[:end]
	}
	return strings.TrimSpace(value)
}

func releaseIsNewerThanBuild(publishedAt, buildTime string) bool {
	published, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(publishedAt))
	if err != nil {
		return false
	}
	build, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(buildTime))
	if err != nil {
		return false
	}
	return published.After(build)
}

func validReleaseCommit(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 7 || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}

func sameReleaseCommit(current, target string) bool {
	current = strings.ToLower(strings.TrimSpace(current))
	target = strings.ToLower(strings.TrimSpace(target))
	if !validReleaseCommit(current) || !validReleaseCommit(target) {
		return false
	}
	shorter := len(current)
	if len(target) < shorter {
		shorter = len(target)
	}
	if shorter < 7 {
		return false
	}
	return current[:shorter] == target[:shorter]
}

func SelectNextRelease(current string, releases []Release) (Release, bool) {
	currentVersion, err := ParseVersion(current)
	if err != nil {
		return Release{}, false
	}
	candidates := make([]Release, 0, len(releases))
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		version, err := ParseVersion(release.TagName)
		if err != nil || version.Compare(currentVersion) <= 0 {
			continue
		}
		release.TagName = version.String()
		candidates = append(candidates, release)
	}
	if len(candidates) == 0 {
		return Release{}, false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, _ := ParseVersion(candidates[i].TagName)
		right, _ := ParseVersion(candidates[j].TagName)
		return left.Compare(right) < 0
	})
	return candidates[len(candidates)-1], true
}

// UpgradePath lists every stable release strictly between current and target,
// in ascending order, so the console can show what a direct update passes over.
// Versions the release list does not cover are silently skipped.
func UpgradePath(current, target string, releases []Release) []string {
	currentVersion, err := ParseVersion(current)
	if err != nil {
		return nil
	}
	targetVersion, err := ParseVersion(target)
	if err != nil || targetVersion.Compare(currentVersion) <= 0 {
		return nil
	}
	intermediate := make([]Release, 0, len(releases))
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		version, err := ParseVersion(release.TagName)
		if err != nil {
			continue
		}
		if version.Compare(currentVersion) > 0 && version.Compare(targetVersion) < 0 {
			release.TagName = version.String()
			intermediate = append(intermediate, release)
		}
	}
	if len(intermediate) == 0 {
		return nil
	}
	sort.SliceStable(intermediate, func(i, j int) bool {
		left, _ := ParseVersion(intermediate[i].TagName)
		right, _ := ParseVersion(intermediate[j].TagName)
		return left.Compare(right) < 0
	})
	path := make([]string, 0, len(intermediate))
	for _, release := range intermediate {
		path = append(path, release.TagName)
	}
	return path
}

func SelectPreviousReleases(current string, releases []Release, limit int) []Release {
	currentVersion, err := ParseVersion(current)
	if err != nil || limit <= 0 {
		return nil
	}
	candidates := make([]Release, 0, len(releases))
	seen := map[string]bool{}
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		version, err := ParseVersion(release.TagName)
		if err != nil || version.Compare(currentVersion) >= 0 || seen[version.String()] {
			continue
		}
		release.TagName = version.String()
		seen[version.String()] = true
		candidates = append(candidates, release)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, _ := ParseVersion(candidates[i].TagName)
		right, _ := ParseVersion(candidates[j].TagName)
		return left.Compare(right) > 0
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates
}

// SelectRecentReleases returns a bounded newest-first history for the System page:
// the latest update when one exists, the running version, a few older rollback
// targets, then skipped versions in between. Extra older releases fill remaining slots.
func SelectRecentReleases(current string, releases []Release, limit int) []Release {
	if limit <= 0 {
		return nil
	}
	currentVersion, err := ParseVersion(current)
	if err != nil {
		return nil
	}
	stable := make([]Release, 0, len(releases)+1)
	byTag := map[string]Release{}
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		version, err := ParseVersion(release.TagName)
		if err != nil {
			continue
		}
		release.TagName = version.String()
		if _, exists := byTag[release.TagName]; exists {
			continue
		}
		byTag[release.TagName] = release
		stable = append(stable, release)
	}
	currentTag := currentVersion.String()
	if _, exists := byTag[currentTag]; !exists {
		stub := Release{TagName: currentTag}
		byTag[currentTag] = stub
		stable = append(stable, stub)
	}
	if len(stable) == 0 {
		return nil
	}
	sort.SliceStable(stable, func(i, j int) bool {
		left, _ := ParseVersion(stable[i].TagName)
		right, _ := ParseVersion(stable[j].TagName)
		return left.Compare(right) > 0
	})

	wanted := make([]string, 0, limit)
	add := func(tag string) {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			return
		}
		if _, ok := byTag[tag]; !ok {
			return
		}
		for _, existing := range wanted {
			if existing == tag {
				return
			}
		}
		if len(wanted) >= limit {
			return
		}
		wanted = append(wanted, tag)
	}

	if next, ok := SelectNextRelease(current, releases); ok {
		add(next.TagName)
	}
	add(currentVersion.String())
	for _, release := range SelectPreviousReleases(current, releases, 3) {
		add(release.TagName)
	}
	if next, ok := SelectNextRelease(current, releases); ok {
		skipped := UpgradePath(current, next.TagName, releases)
		for i := len(skipped) - 1; i >= 0; i-- {
			add(skipped[i])
		}
	}
	for _, release := range stable {
		add(release.TagName)
	}

	selected := make([]Release, 0, len(wanted))
	for _, tag := range wanted {
		selected = append(selected, byTag[tag])
	}
	sort.SliceStable(selected, func(i, j int) bool {
		left, _ := ParseVersion(selected[i].TagName)
		right, _ := ParseVersion(selected[j].TagName)
		return left.Compare(right) > 0
	})
	return selected
}
