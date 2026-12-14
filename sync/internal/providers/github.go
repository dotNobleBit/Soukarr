package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

var _ Provider = (*GitHubProvider)(nil)

const (
	githubDefaultAPI = "https://api.github.com/"
	githubPageSize   = 100
)

var (
	githubOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	githubRepoPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// GitHubProvider discovers and streams release assets or Actions artifacts.
type GitHubProvider struct {
	api       *github.Client
	storage   *http.Client
	name      string
	owner     string
	repo      string
	mode      config.SourceMode
	branch    string
	files     []string
	artifacts []string
}

// NewGitHubProvider creates a provider from a validated GitHub source.
func NewGitHubProvider(source config.Source) (Provider, error) {
	return newGitHubProvider(source, http.DefaultTransport)
}

func newGitHubProvider(source config.Source, transport http.RoundTripper) (Provider, error) {
	if source.Type != config.GitHub {
		return nil, errors.New("GitHub provider requires a GitHub source")
	}
	if source.Username != "" || source.Password != "" {
		return nil, errors.New("GitHub authentication requires TOKEN")
	}
	switch source.Mode {
	case config.Release:
		if len(source.Files) == 0 {
			return nil, errors.New("GitHub release mode requires FILES")
		}
	case config.Artifact:
		if source.Branch == "" || len(source.Artifacts) == 0 {
			return nil, errors.New("GitHub artifact mode requires BRANCH and ARTIFACTS")
		}
	default:
		return nil, errors.New("unsupported GitHub source mode")
	}
	owner, repo, endpoint, err := githubRepository(source.URL, source.APIURL)
	if err != nil {
		return nil, err
	}
	api, storage, err := githubClients(endpoint, source.Token, transport)
	if err != nil {
		return nil, err
	}
	return &GitHubProvider{
		api: api, storage: storage, name: source.Name, owner: owner, repo: repo,
		mode: source.Mode, branch: source.Branch,
		files: slices.Clone(source.Files), artifacts: slices.Clone(source.Artifacts),
	}, nil
}

func githubRepository(repositoryURL, apiURL string) (owner, repo string, endpoint *url.URL, err error) {
	repository, err := url.Parse(repositoryURL)
	if err != nil || !validHTTPSURL(repository) || repository.RawPath != "" ||
		repository.ForceQuery || repository.RawQuery != "" || strings.Contains(repositoryURL, "#") {
		return "", "", nil, errors.New("GitHub URL must be an HTTPS repository URL without credentials, query or fragment")
	}
	owner, repo, _ = strings.Cut(strings.TrimSuffix(strings.TrimPrefix(repository.Path, "/"), "/"), "/")
	repo = strings.TrimSuffix(repo, ".git")
	if !githubOwnerPattern.MatchString(owner) || !githubRepoPattern.MatchString(repo) || repo == "." || repo == ".." {
		return "", "", nil, errors.New("GitHub URL path must be /OWNER/REPOSITORY")
	}
	if apiURL == "" {
		if !strings.EqualFold(repository.Hostname(), "github.com") ||
			(repository.Port() != "" && repository.Port() != "443") {
			return "", "", nil, errors.New("GitHub Enterprise repositories require an explicit API_URL")
		}
		apiURL = githubDefaultAPI
	}
	endpoint, err = url.Parse(apiURL)
	if err != nil || !validHTTPSURL(endpoint) || endpoint.RawPath != "" ||
		endpoint.ForceQuery || endpoint.RawQuery != "" || strings.Contains(apiURL, "#") {
		return "", "", nil, errors.New("GitHub API_URL must use HTTPS without credentials, query or fragment")
	}
	basePath := strings.TrimSuffix(endpoint.Path, "/")
	if basePath != "" && (path.Clean(basePath) != basePath || strings.ContainsAny(basePath, " \\")) {
		return "", "", nil, errors.New("GitHub API_URL must have a canonical path")
	}
	endpoint.Path = basePath + "/"
	return owner, repo, endpoint, nil
}

func (p *GitHubProvider) Discover(ctx context.Context) ([]Artifact, error) {
	if p.mode == config.Release {
		return p.discoverReleases(ctx)
	}
	return p.discoverActions(ctx)
}

func (p *GitHubProvider) discoverReleases(ctx context.Context) ([]Artifact, error) {
	var artifacts []Artifact
	seen := make(map[int64]bool)
	for page := 1; page != 0; {
		releases, response, err := p.api.Repositories.ListReleases(ctx, p.owner, p.repo,
			&github.ListOptions{Page: page, PerPage: githubPageSize})
		if err != nil {
			return nil, githubError(ctx, "list releases", response, err)
		}
		if releases == nil {
			return nil, errIncomplete
		}
		for _, release := range releases {
			if release == nil || release.ID <= 0 {
				return nil, errIncomplete
			}
			if release.Draft || release.Prerelease || release.PublishedAt == nil || release.PublishedAt.IsZero() {
				continue
			}
			assets, err := p.releaseAssets(ctx, release, seen)
			if err != nil {
				return nil, err
			}
			artifacts = append(artifacts, assets...)
		}
		page, err = githubNextPage(page, response)
		if err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

func (p *GitHubProvider) releaseAssets(ctx context.Context, release *github.RepositoryRelease, seen map[int64]bool) ([]Artifact, error) {
	var artifacts []Artifact
	for page := 1; page != 0; {
		assets, response, err := p.api.Repositories.ListReleaseAssets(ctx, p.owner, p.repo, release.ID,
			&github.ListOptions{Page: page, PerPage: githubPageSize})
		if err != nil {
			return nil, githubError(ctx, "list release assets", response, err)
		}
		if assets == nil {
			return nil, errIncomplete
		}
		for _, asset := range assets {
			if asset == nil || asset.GetName() == "" {
				return nil, errIncomplete
			}
			if !slices.ContainsFunc(p.files, func(pattern string) bool {
				matches, _ := path.Match(pattern, asset.GetName())
				return matches
			}) {
				continue
			}
			id := asset.GetID()
			if id <= 0 {
				return nil, errors.New("GitHub list release assets: invalid upstream asset ID")
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			var size *int64
			if asset.Size != nil && *asset.Size >= 0 {
				bytes := int64(*asset.Size)
				size = &bytes
			}
			artifact := p.artifact(id, asset.GetName(), asset.GetDigest(), size, asset.CreatedAt)
			artifact.Version = release.TagName
			artifacts = append(artifacts, artifact)
		}
		page, err = githubNextPage(page, response)
		if err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

func (p *GitHubProvider) discoverActions(ctx context.Context) ([]Artifact, error) {
	var artifacts []Artifact
	runs := make(map[int64]bool)
	var received int64
	seen := make(map[int64]bool)
	now := time.Now()
	for page := 1; page != 0; {
		list, response, err := p.api.Actions.ListArtifacts(ctx, p.owner, p.repo,
			&github.ListArtifactsOptions{ListOptions: github.ListOptions{Page: page, PerPage: githubPageSize}})
		if err != nil {
			return nil, githubError(ctx, "list Actions artifacts", response, err)
		}
		if response == nil || list == nil || list.Artifacts == nil {
			return nil, errors.New("GitHub list Actions artifacts: invalid upstream response")
		}
		received += int64(len(list.Artifacts))
		if list.TotalCount != nil && response.NextPage == 0 && received != *list.TotalCount {
			return nil, errIncomplete
		}
		for _, asset := range list.Artifacts {
			if asset == nil || asset.GetName() == "" {
				return nil, errIncomplete
			}
			if !slices.Contains(p.artifacts, asset.GetName()) || asset.GetExpired() ||
				(asset.ExpiresAt != nil && !asset.ExpiresAt.IsZero() && !asset.ExpiresAt.After(now)) {
				continue
			}
			id := asset.GetID()
			if id <= 0 {
				return nil, errors.New("GitHub list Actions artifacts: invalid upstream artifact ID")
			}
			if seen[id] || asset.WorkflowRun == nil || asset.WorkflowRun.GetID() <= 0 {
				continue
			}
			seen[id] = true
			runID := asset.WorkflowRun.GetID()
			accepted, cached := runs[runID]
			if !cached {
				accepted, err = p.eligibleRun(ctx, runID)
				if err != nil {
					return nil, err
				}
				runs[runID] = accepted
			}
			if accepted {
				artifacts = append(artifacts, p.artifact(id, asset.GetName(), asset.GetDigest(), asset.SizeInBytes, asset.CreatedAt))
			}
		}
		page, err = githubNextPage(page, response)
		if err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

func (p *GitHubProvider) eligibleRun(ctx context.Context, id int64) (bool, error) {
	run, response, err := p.api.Actions.GetWorkflowRunByID(ctx, p.owner, p.repo, id)
	if err != nil {
		return false, githubError(ctx, "get workflow run", response, err)
	}
	if run == nil || run.GetID() != id {
		return false, errors.New("GitHub get workflow run: invalid upstream response")
	}
	baseID := run.GetRepository().GetID()
	fullName := run.GetRepository().GetFullName()
	return run.GetStatus() == "completed" && run.GetConclusion() == "success" &&
		run.GetHeadBranch() == p.branch && baseID > 0 && baseID == run.GetHeadRepository().GetID() &&
		(fullName == "" || strings.EqualFold(fullName, p.owner+"/"+p.repo)), nil
}

func (p *GitHubProvider) artifact(id int64, name, digest string, size *int64, createdAt *github.Timestamp) Artifact {
	artifact := Artifact{
		ID: strconv.FormatInt(id, 10), Name: name, SourceName: p.name, SHA256: githubDigest(digest),
	}
	if size != nil && *size >= 0 {
		artifact.Size = size
	}
	if createdAt != nil {
		artifact.CreatedAt = createdAt.Time
	}
	return artifact
}

func githubDigest(digest string) string {
	digest = strings.TrimPrefix(strings.ToLower(digest), "sha256:")
	if len(digest) != 2*sha256.Size {
		return ""
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return ""
	}
	return digest
}

func githubNextPage(current int, response *github.Response) (int, error) {
	if response == nil || (response.NextPage != 0 && response.NextPage != current+1) || (response.NextPage == 0 && response.LastPage > current) {
		return 0, errors.New("GitHub discovery: invalid upstream pagination")
	}
	return response.NextPage, nil
}
