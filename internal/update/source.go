package update

import (
	"fmt"
	"strings"
)

const (
	UpdateSourceUpstream = "upstream"
	UpdateSourceFork     = "fork"
)

// UpdateSourceInfo is the closed, server-owned mapping from a console source
// choice to the release and image repositories the host updater may use.
type UpdateSourceInfo struct {
	ID               string `json:"id"`
	Label            string `json:"label"`
	GitHubRepository string `json:"github_repository"`
	ImageRepository  string `json:"image_repository"`
}

var supportedUpdateSources = []UpdateSourceInfo{
	{ID: UpdateSourceUpstream, Label: "Upstream", GitHubRepository: "caigee-cmd/cli2api", ImageRepository: "ghcr.io/caigee-cmd/cli2api"},
	{ID: UpdateSourceFork, Label: "Personal fork", GitHubRepository: "guyu233/cli2api", ImageRepository: "ghcr.io/guyu233/cli2api"},
}

func SupportedUpdateSources() []UpdateSourceInfo {
	out := make([]UpdateSourceInfo, len(supportedUpdateSources))
	copy(out, supportedUpdateSources)
	return out
}

func NormalizeUpdateSource(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", UpdateSourceUpstream:
		return UpdateSourceUpstream, nil
	case UpdateSourceFork, "guyu":
		return UpdateSourceFork, nil
	default:
		return "", fmt.Errorf("unknown update source %q", value)
	}
}

func UpdateSourceInfoFor(value string) (UpdateSourceInfo, error) {
	source, err := NormalizeUpdateSource(value)
	if err != nil {
		return UpdateSourceInfo{}, err
	}
	for _, info := range supportedUpdateSources {
		if info.ID == source {
			return info, nil
		}
	}
	return UpdateSourceInfo{}, fmt.Errorf("unsupported update source %q", value)
}

func UpdateSourceInfoOrDefault(value string) UpdateSourceInfo {
	info, err := UpdateSourceInfoFor(value)
	if err == nil {
		return info
	}
	return supportedUpdateSources[0]
}
