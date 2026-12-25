package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const defaultGitHubAPI = "https://api.github.com"

type GitHubReleaseSource struct {
	client  *http.Client
	baseURL string
	mu      sync.RWMutex
	repo    string
	token   string
}

func NewGitHubReleaseSource(repo, token string) *GitHubReleaseSource {
	// Release list uses ?page= pagination, not 3xx. Do not follow redirects so a
	// forged Location cannot SSRF while carrying UPDATE_GITHUB_TOKEN.
	client := providers.ApplyCloudDialGuard(providers.NewHTTPClientWithRedirect(20*time.Second, func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}))
	return &GitHubReleaseSource{client: client, baseURL: defaultGitHubAPI, repo: repo, token: strings.TrimSpace(token)}
}

func (s *GitHubReleaseSource) SetRepo(repo string) bool {
	repo = strings.Trim(strings.TrimSpace(repo), "/")
	s.mu.Lock()
	changed := s.repo != repo
	s.repo = repo
	s.mu.Unlock()
	return changed
}

func (s *GitHubReleaseSource) repository() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repo
}

func (s *GitHubReleaseSource) ListReleases(ctx context.Context) ([]Release, error) {
	if strings.TrimSpace(s.repository()) == "" {
		return nil, fmt.Errorf("update repository required")
	}
	releases := make([]Release, 0, 100)
	for page := 1; ; page++ {
		batch, err := s.listReleasePage(ctx, page)
		if err != nil {
			return nil, err
		}
		releases = append(releases, batch...)
		if len(batch) < 100 {
			return releases, nil
		}
	}
}

func (s *GitHubReleaseSource) listReleasePage(ctx context.Context, page int) ([]Release, error) {
	requestURL := fmt.Sprintf("%s/repos/%s/releases?per_page=100&page=%d", strings.TrimRight(s.baseURL, "/"), s.repository(), page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "cli2api-updater")
	if s.token != "" && isTrustedGitHubAPI(req.URL) {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch releases: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases returned %d", resp.StatusCode)
	}
	var releases []Release
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 2<<20))
	if err := decoder.Decode(&releases); err != nil {
		return nil, fmt.Errorf("decode releases: %w", err)
	}
	return releases, nil
}

func isTrustedGitHubAPI(value *url.URL) bool {
	return value != nil && value.Scheme == "https" && value.User == nil && strings.EqualFold(value.Host, "api.github.com")
}
