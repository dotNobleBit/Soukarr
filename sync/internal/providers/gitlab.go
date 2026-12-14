package providers

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	gitlab "gitlab.com/gitlab-org/api/client-go/v3"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

var _ Provider = (*GitLabProvider)(nil)

const gitLabPageSize = 100

var gitLabPathSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// GitLabProvider discovers release links or CI job archives for one project.
type GitLabProvider struct {
	api      *gitlab.Client
	apiHTTP  *http.Client
	storage  *http.Client
	endpoint *url.URL
	web      *url.URL
	project  string
	source   config.Source
}

// NewGitLabProvider creates a provider from a configured GitLab source.
func NewGitLabProvider(source config.Source) (Provider, error) {
	return newGitLabProvider(source, http.DefaultTransport)
}

func newGitLabProvider(source config.Source, transport http.RoundTripper) (Provider, error) {
	if source.Type != config.GitLab {
		return nil, errors.New("GitLab provider requires a GitLab source")
	}
	if source.Username != "" || source.Password != "" {
		return nil, errors.New("GitLab authentication requires TOKEN")
	}
	switch source.Mode {
	case config.Release:
		if len(source.Files) == 0 {
			return nil, errors.New("GitLab release mode requires FILES")
		}
	case config.Artifact:
		if source.Branch == "" || len(source.Artifacts) == 0 {
			return nil, errors.New("GitLab artifact mode requires BRANCH and ARTIFACTS")
		}
	default:
		return nil, errors.New("unsupported GitLab source mode")
	}

	web, endpoint, project, err := gitLabProjectURLs(source.URL, source.APIURL)
	if err != nil {
		return nil, err
	}
	apiHTTP := &http.Client{
		Transport: apiOriginTransport{origin: endpoint.Host, base: transport},
		Timeout:   apiTimeout,
		// Never let net/http carry the custom token header across redirects.
		// The download code handles redirects explicitly.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	api, err := gitlab.NewClient(source.Token,
		gitlab.WithBaseURL(endpoint.String()), gitlab.WithHTTPClient(apiHTTP),
		gitlab.WithCustomRetryMax(0), gitlab.WithURLWarningLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		return nil, errors.New("could not configure GitLab API client")
	}
	source.Files = slices.Clone(source.Files)
	source.Artifacts = slices.Clone(source.Artifacts)
	return &GitLabProvider{
		api: api, apiHTTP: apiHTTP, storage: storageClient(transport),
		endpoint: endpoint, web: web, project: project, source: source,
	}, nil
}

func gitLabProjectURLs(repositoryURL, apiURL string) (web, endpoint *url.URL, project string, err error) {
	web, err = url.Parse(repositoryURL)
	if err != nil || !validHTTPSURL(web) || web.RawPath != "" ||
		web.ForceQuery || web.RawQuery != "" || strings.Contains(repositoryURL, "#") {
		return nil, nil, "", errors.New("GitLab URL must be an HTTPS project URL without credentials, query or fragment")
	}
	if apiURL == "" {
		if !strings.EqualFold(web.Hostname(), "gitlab.com") || (web.Port() != "" && web.Port() != "443") {
			return nil, nil, "", errors.New("self-hosted GitLab requires an explicit API_URL")
		}
		apiURL = "https://gitlab.com/api/v4"
	}
	endpoint, err = url.Parse(apiURL)
	if err != nil || !validHTTPSURL(endpoint) || endpoint.RawPath != "" ||
		endpoint.ForceQuery || endpoint.RawQuery != "" || strings.Contains(apiURL, "#") {
		return nil, nil, "", errors.New("GitLab API_URL must use HTTPS without credentials, query or fragment")
	}
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/")
	if !strings.HasSuffix(endpoint.Path, "/api/v4") || endpoint.Path != path.Clean(endpoint.Path) ||
		strings.ContainsAny(endpoint.Path, " \\") {
		return nil, nil, "", errors.New("GitLab API_URL must be a canonical API base ending in /api/v4")
	}
	web.Path = strings.TrimSuffix(strings.TrimSuffix(web.Path, "/"), ".git")
	projectPath := web.Path
	// A self-managed GitLab can be installed under a common URL prefix.
	if prefix := strings.TrimSuffix(endpoint.Path, "/api/v4"); prefix != "" && sameHTTPSOrigin(web, endpoint) &&
		strings.HasPrefix(projectPath, prefix+"/") {
		projectPath = strings.TrimPrefix(projectPath, prefix)
	}
	project = strings.TrimPrefix(projectPath, "/")
	segments := strings.Split(project, "/")
	if len(segments) < 2 {
		return nil, nil, "", errors.New("GitLab URL must include a namespace and project")
	}
	for _, segment := range segments {
		if !gitLabPathSegment.MatchString(segment) {
			return nil, nil, "", errors.New("GitLab URL contains an invalid project path segment")
		}
	}
	return web, endpoint, project, nil
}

func (p *GitLabProvider) Discover(ctx context.Context) ([]Artifact, error) {
	if p.source.Mode == config.Release {
		return p.discoverReleases(ctx)
	}
	return p.discoverJobs(ctx)
}

func (p *GitLabProvider) discoverReleases(ctx context.Context) ([]Artifact, error) {
	var artifacts []Artifact
	seen := make(map[string]bool)
	now := time.Now()
	for page := int64(1); page != 0; {
		releases, response, err := p.api.Releases.ListReleases(p.project, &gitlab.ListReleasesOptions{
			ListOptions: gitlab.ListOptions{Page: page, PerPage: gitLabPageSize},
		}, gitlab.WithContext(ctx))
		if err != nil {
			return nil, gitLabError(ctx, "list releases", response, err)
		}
		if releases == nil {
			return nil, errIncomplete
		}
		for _, release := range releases {
			if release == nil || release.TagName == "" || release.ReleasedAt == nil {
				return nil, errIncomplete
			}
			if release.UpcomingRelease ||
				release.ReleasedAt.IsZero() || release.ReleasedAt.After(now) || !validGitLabTag(release.TagName) {
				continue
			}
			if release.Assets.Links == nil {
				return nil, errIncomplete
			}
			for _, link := range release.Assets.Links {
				if link == nil || link.ID <= 0 || link.Name == "" {
					return nil, errIncomplete
				}
				if !p.matchesReleaseLink(link) {
					continue
				}
				_, usableURL := gitLabAssetURL(link.URL)
				if p.directAssetPath(release.TagName, link.DirectAssetURL) == "" && !usableURL {
					continue
				}
				id := base64.RawURLEncoding.EncodeToString([]byte(release.TagName)) + ":" + strconv.FormatInt(link.ID, 10)
				if seen[id] {
					continue
				}
				seen[id] = true
				artifact := Artifact{ID: id, Name: link.Name, SourceName: p.source.Name, Version: release.TagName}
				if release.CreatedAt != nil {
					artifact.CreatedAt = *release.CreatedAt
				}
				artifacts = append(artifacts, artifact)
			}
		}
		page, err = nextGitLabPage(page, response)
		if err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

func (p *GitLabProvider) matchesReleaseLink(link *gitlab.ReleaseLink) bool {
	return link != nil && link.ID > 0 && link.Name != "" && slices.ContainsFunc(p.source.Files, func(pattern string) bool {
		match, _ := path.Match(pattern, link.Name)
		return match
	})
}

func (p *GitLabProvider) projectID(ctx context.Context) (int64, error) {
	project, response, err := p.api.Projects.GetProject(p.project, nil, gitlab.WithContext(ctx))
	if err != nil {
		return 0, gitLabError(ctx, "get project", response, err)
	}
	if project == nil || project.ID <= 0 || !strings.EqualFold(project.PathWithNamespace, p.project) {
		return 0, errors.New("GitLab get project: invalid upstream project identity")
	}
	return project.ID, nil
}

func (p *GitLabProvider) discoverJobs(ctx context.Context) ([]Artifact, error) {
	projectID, err := p.projectID(ctx)
	if err != nil {
		return nil, err
	}
	var artifacts []Artifact
	seenPipelines := make(map[int64]bool)
	now := time.Now()
	for page := int64(1); page != 0; {
		pipelines, response, err := p.api.Pipelines.ListProjectPipelines(projectID, &gitlab.ListProjectPipelinesOptions{
			ListOptions: gitlab.ListOptions{Page: page, PerPage: gitLabPageSize},
			Status:      new(gitlab.BuildStateValue("success")),
			Ref:         &p.source.Branch,
		}, gitlab.WithContext(ctx))
		if err != nil {
			return nil, gitLabError(ctx, "list pipelines", response, err)
		}
		if pipelines == nil {
			return nil, errIncomplete
		}
		for _, pipeline := range pipelines {
			if pipeline == nil || pipeline.ID <= 0 || pipeline.ProjectID <= 0 || pipeline.Ref == "" || pipeline.Status == "" {
				return nil, errIncomplete
			}
			if pipeline.ProjectID != projectID ||
				pipeline.Status != "success" || pipeline.Ref != p.source.Branch || seenPipelines[pipeline.ID] {
				continue
			}
			seenPipelines[pipeline.ID] = true
			jobs, err := p.pipelineArtifacts(ctx, projectID, pipeline.ID, now)
			if err != nil {
				return nil, err
			}
			artifacts = append(artifacts, jobs...)
		}
		page, err = nextGitLabPage(page, response)
		if err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

func (p *GitLabProvider) pipelineArtifacts(ctx context.Context, projectID, pipelineID int64, now time.Time) ([]Artifact, error) {
	jobsByName := make(map[string]*gitlab.Job)
	for page := int64(1); page != 0; {
		jobs, response, err := p.api.Jobs.ListPipelineJobs(projectID, pipelineID, &gitlab.ListJobsOptions{
			ListOptions:    gitlab.ListOptions{Page: page, PerPage: gitLabPageSize},
			IncludeRetried: new(false),
		}, gitlab.WithContext(ctx))
		if err != nil {
			return nil, gitLabError(ctx, "list pipeline jobs", response, err)
		}
		if jobs == nil {
			return nil, errIncomplete
		}
		for _, job := range jobs {
			if job == nil || job.ID <= 0 || job.Name == "" || job.Status == "" {
				return nil, errIncomplete
			}
			if !slices.Contains(p.source.Artifacts, job.Name) ||
				(job.Project != nil && job.Project.ID != projectID) ||
				(job.Pipeline.ProjectID != 0 && job.Pipeline.ProjectID != projectID) ||
				(job.Pipeline.ID != 0 && job.Pipeline.ID != pipelineID) {
				continue
			}
			// If a server includes multiple attempts, only the latest counts,
			// even if it failed or no longer has an archive.
			if prev := jobsByName[job.Name]; prev == nil || job.ID > prev.ID {
				jobsByName[job.Name] = job
			}
		}
		page, err = nextGitLabPage(page, response)
		if err != nil {
			return nil, err
		}
	}

	var artifacts []Artifact
	for _, job := range jobsByName {
		if job.Status != "success" || job.Tag || (job.Ref != "" && job.Ref != p.source.Branch) ||
			(job.ErasedAt != nil && !job.ErasedAt.IsZero()) ||
			(job.ArtifactsExpireAt != nil && !job.ArtifactsExpireAt.IsZero() && !job.ArtifactsExpireAt.After(now)) {
			continue
		}
		filename, size := job.ArtifactsFile.Filename, job.ArtifactsFile.Size
		for _, file := range job.Artifacts {
			if file.FileType == "archive" && (filename == "" || file.Filename == filename) {
				filename = file.Filename
				if size <= 0 {
					size = file.Size
				}
				break
			}
		}
		if filename == "" {
			continue
		}
		artifact := Artifact{ID: strconv.FormatInt(job.ID, 10), Name: filename, SourceName: p.source.Name}
		if size > 0 {
			artifact.Size = &size
		}
		if job.CreatedAt != nil {
			artifact.CreatedAt = *job.CreatedAt
		}
		artifacts = append(artifacts, artifact)
	}
	// Stable order keeps consecutive diagnostic runs easy to compare.
	slices.SortFunc(artifacts, func(a, b Artifact) int { return strings.Compare(a.ID, b.ID) })
	return artifacts, nil
}

func nextGitLabPage(current int64, response *gitlab.Response) (int64, error) {
	if response == nil {
		return 0, errors.New("GitLab discovery: invalid upstream pagination")
	}
	next := response.NextPage
	if next == 0 && response.NextLink != "" {
		link, err := url.Parse(response.NextLink)
		if err != nil {
			return 0, errors.New("GitLab discovery: invalid upstream pagination")
		}
		// Use only the page number and keep requesting the scoped API endpoint.
		next, err = strconv.ParseInt(link.Query().Get("page"), 10, 64)
		if err != nil || next == 0 {
			return 0, errors.New("GitLab discovery: invalid upstream pagination")
		}
	}
	if (next != 0 && next != current+1) || (next == 0 && response.TotalPages > current) {
		return 0, errors.New("GitLab discovery: invalid upstream pagination")
	}
	return next, nil
}

func validGitLabTag(tag string) bool {
	if tag == "" || len(tag) > 1024 || strings.Contains(tag, "..") || strings.Contains(tag, "@{") ||
		strings.ContainsAny(tag, "~^:?*[\\") || strings.IndexFunc(tag, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(tag, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func gitLabError(ctx context.Context, operation string, response *gitlab.Response, err error) error {
	if ctx.Err() == nil && response != nil && response.Response != nil {
		return gitLabStatusError(operation, response.Response)
	}
	return safeRequestError(ctx, "GitLab", operation, err)
}

func gitLabStatusError(operation string, response *http.Response) error {
	category := errors.New("unexpected upstream response")
	switch response.StatusCode {
	case http.StatusUnauthorized:
		category = ErrAuthentication
	case http.StatusForbidden:
		category = ErrPermissions
	case http.StatusNotFound, http.StatusGone:
		category = errors.New("project or artifact not found or expired")
	case http.StatusTooManyRequests:
		category = ErrRateLimited
	default:
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			category = errors.New("invalid upstream response")
		}
	}
	return fmt.Errorf("GitLab %s: %w (HTTP %d)", operation, category, response.StatusCode)
}
