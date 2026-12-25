package update

import (
	"context"
	"strings"
	"sync"
	"time"
)

type ReleaseSource interface {
	ListReleases(context.Context) ([]Release, error)
}

type Info struct {
	CurrentVersion       string    `json:"current_version"`
	NextVersion          string    `json:"next_version,omitempty"`
	MinCompatibleVersion string    `json:"min_compatible_version,omitempty"`
	SameVersion          bool      `json:"same_version,omitempty"`
	SkippedVersions      []string  `json:"skipped_versions,omitempty"`
	RollbackVersions     []Release `json:"rollback_versions,omitempty"`
	RecentReleases       []Release `json:"recent_releases,omitempty"`
	HasUpdate            bool      `json:"has_update"`
	Managed              bool      `json:"managed"`
	Cached               bool      `json:"cached"`
	Warning              string    `json:"warning,omitempty"`
	Release              *Release  `json:"release,omitempty"`
	Source               string    `json:"source,omitempty"`
	GitHubRepository     string    `json:"github_repository,omitempty"`
	ImageRepository      string    `json:"image_repository,omitempty"`
	SourceConfigurable   bool      `json:"source_configurable,omitempty"`
}

type Checker struct {
	currentVersion   string
	currentCommit    string
	currentBuildTime string
	source           ReleaseSource
	cacheTTL         time.Duration
	sourceMu         sync.Mutex
	mu               sync.Mutex
	cached           *Info
	expiresAt        time.Time
}

func NewChecker(currentVersion string, source ReleaseSource, metadata ...string) *Checker {
	commit, buildTime := "", ""
	if len(metadata) > 0 {
		commit = strings.TrimSpace(metadata[0])
	}
	if len(metadata) > 1 {
		buildTime = strings.TrimSpace(metadata[1])
	}
	return &Checker{currentVersion: currentVersion, currentCommit: commit, currentBuildTime: buildTime, source: source, cacheTTL: 10 * time.Minute}
}

// SetRepository switches the release source without leaking a cached result
// from the previous repository. It is intentionally limited to source
// implementations that expose SetRepo; arbitrary URLs are never accepted.
func (c *Checker) SetRepository(repo string) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return
	}
	c.sourceMu.Lock()
	defer c.sourceMu.Unlock()
	setter, ok := c.source.(interface{ SetRepo(string) bool })
	if !ok {
		return
	}
	if !setter.SetRepo(repo) {
		return
	}
	c.mu.Lock()
	c.cached = nil
	c.expiresAt = time.Time{}
	c.mu.Unlock()
}

func (c *Checker) Check(ctx context.Context, force bool) (Info, error) {
	c.sourceMu.Lock()
	defer c.sourceMu.Unlock()
	current, err := ParseVersion(c.currentVersion)
	if err != nil {
		return Info{CurrentVersion: c.currentVersion, Managed: false, Warning: "development build"}, nil
	}
	currentVersion := current.String()
	if !force {
		c.mu.Lock()
		if c.cached != nil && time.Now().Before(c.expiresAt) {
			info := *c.cached
			info.Cached = true
			c.mu.Unlock()
			return info, nil
		}
		c.mu.Unlock()
	}
	releases, err := c.source.ListReleases(ctx)
	if err != nil {
		if force {
			return Info{}, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.cached != nil {
			info := *c.cached
			info.Cached = true
			info.Warning = err.Error()
			return info, nil
		}
		return Info{}, err
	}
	info := Info{CurrentVersion: currentVersion, Managed: true}
	if next, ok, sameVersion := SelectLatestRelease(currentVersion, c.currentCommit, c.currentBuildTime, releases); ok {
		minimum, markerErr := ReleaseMinimumCompatibleVersion(next)
		if markerErr != nil {
			return Info{}, markerErr
		}
		info.HasUpdate = true
		info.NextVersion = next.TagName
		info.MinCompatibleVersion = minimum
		info.SameVersion = sameVersion
		info.SkippedVersions = UpgradePath(currentVersion, next.TagName, releases)
		info.Release = &next
	}
	info.RollbackVersions = SelectPreviousReleases(currentVersion, releases, 3)
	info.RecentReleases = SelectRecentReleases(currentVersion, releases, 8)
	c.mu.Lock()
	c.cached = &info
	c.expiresAt = time.Now().Add(c.cacheTTL)
	c.mu.Unlock()
	return info, nil
}
