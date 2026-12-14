package providers

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	gitlab "gitlab.com/gitlab-org/api/client-go/v3"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

func (p *GitLabProvider) Download(ctx context.Context, artifact Artifact) (io.ReadCloser, error) {
	if !strings.EqualFold(p.source.Name, artifact.SourceName) {
		return nil, errors.New("GitLab download: artifact belongs to another source")
	}
	if artifact.Size != nil && *artifact.Size > artifactSizeLimit {
		return nil, errArtifactTooLarge
	}
	if p.source.Mode == config.Release {
		return p.downloadReleaseLink(ctx, artifact.ID)
	}
	if !positiveGitLabID(artifact.ID) {
		return nil, errors.New("GitLab download: invalid job artifact identifier")
	}
	// The job ID is scoped to the configured project by GitLab's REST API.
	target := p.endpoint.JoinPath("projects", gitlab.PathEscape(p.project), "jobs", artifact.ID, "artifacts")
	return p.openDownload(ctx, target, "", true)
}

func (p *GitLabProvider) downloadReleaseLink(ctx context.Context, artifactID string) (io.ReadCloser, error) {
	tagID, linkID, found := strings.Cut(artifactID, ":")
	if !found || len(tagID) > base64.RawURLEncoding.EncodedLen(1024) || !positiveGitLabID(linkID) {
		return nil, errors.New("GitLab download: invalid release asset identifier")
	}
	tagBytes, err := base64.RawURLEncoding.DecodeString(tagID)
	tag := string(tagBytes)
	if err != nil || !validGitLabTag(tag) || base64.RawURLEncoding.EncodeToString(tagBytes) != tagID {
		return nil, errors.New("GitLab download: invalid release asset identifier")
	}
	id, _ := strconv.ParseInt(linkID, 10, 64)
	link, response, err := p.api.ReleaseLinks.GetReleaseLink(p.project, tag, id, gitlab.WithContext(ctx))
	if err != nil {
		return nil, gitLabError(ctx, "get release link", response, err)
	}
	if !p.matchesReleaseLink(link) || link.ID != id {
		return nil, errors.New("GitLab download: release link does not match the configured source")
	}

	direct := p.directAssetPath(tag, link.DirectAssetURL)
	target, valid := gitLabAssetURL(link.URL)
	if direct == "" && !valid {
		return nil, errors.New("GitLab download: unsupported release asset URL")
	}
	if direct == "" && !sameHTTPSOrigin(target, p.endpoint) && !sameHTTPSOrigin(target, p.web) {
		return p.openDownload(ctx, target, "", false)
	}

	// Resolve the numeric project ID once so registry links may use either
	// the project ID or the URL-encoded namespace and project path.
	projectID, err := p.projectID(ctx)
	if err != nil {
		return nil, err
	}
	project := strconv.FormatInt(projectID, 10)
	if direct != "" {
		apiTarget := p.endpoint.JoinPath("projects", project, "releases", gitlab.PathEscape(tag), "downloads", escapeAssetPath(direct))
		return p.openDownload(ctx, apiTarget, project, true)
	}
	if scoped := p.scopedAssetURL(target, project); scoped != nil {
		return p.openDownload(ctx, scoped, project, true)
	}
	return p.openDownload(ctx, target, "", false)
}

// A direct_asset_url is a GitLab web permalink. Use only its verified path
// suffix when building the official project-scoped release download endpoint.
func (p *GitLabProvider) directAssetPath(tag, raw string) string {
	direct, ok := gitLabAssetURL(raw)
	if !ok || !sameHTTPSOrigin(direct, p.web) || direct.ForceQuery || direct.RawQuery != "" {
		return ""
	}
	assetPath, ok := strings.CutPrefix(direct.Path, p.web.Path+"/-/releases/"+tag+"/downloads/")
	if !ok || !cleanAssetPath(assetPath) {
		return ""
	}
	return assetPath
}

// scopedAssetURL limits authenticated release targets to registry downloads
// and job artifacts in the same project. Web job links are rewritten to REST.
func (p *GitLabProvider) scopedAssetURL(target *url.URL, projectID string) *url.URL {
	if target.ForceQuery || target.RawQuery != "" {
		return nil
	}
	if sameHTTPSOrigin(target, p.endpoint) {
		rest, ok := strings.CutPrefix(target.EscapedPath(), p.endpoint.EscapedPath()+"/projects/")
		id, route, _ := strings.Cut(rest, "/")
		project, idErr := url.PathUnescape(id)
		decodedRoute, routeErr := url.PathUnescape(route)
		if ok && idErr == nil && routeErr == nil &&
			(strings.EqualFold(project, p.project) || (projectID != "" && project == projectID)) &&
			cleanAssetPath(decodedRoute) && gitLabAssetRoute(decodedRoute) {
			scoped := *target
			scoped.Host = p.endpoint.Host
			return &scoped
		}
	}

	if sameHTTPSOrigin(target, p.web) {
		rest, ok := strings.CutPrefix(target.Path, p.web.Path+"/-/jobs/")
		job, route, _ := strings.Cut(rest, "/")
		if ok && positiveGitLabID(job) {
			project := projectID
			if project == "" {
				project = gitlab.PathEscape(p.project)
			}
			base := p.endpoint.JoinPath("projects", project, "jobs", job, "artifacts")
			if route == "artifacts/download" {
				return base
			}
			if file, ok := strings.CutPrefix(route, "artifacts/raw/"); ok && cleanAssetPath(file) {
				return base.JoinPath(escapeAssetPath(file))
			}
		}
	}
	return nil
}

func gitLabAssetRoute(route string) bool {
	if file, ok := strings.CutPrefix(route, "packages/generic/"); ok {
		// Package name, version, and filename.
		return strings.Count(file, "/") >= 2
	}
	if rest, ok := strings.CutPrefix(route, "jobs/"); ok {
		job, artifactPath, _ := strings.Cut(rest, "/")
		return positiveGitLabID(job) && (artifactPath == "artifacts" || strings.HasPrefix(artifactPath, "artifacts/"))
	}
	return false
}

func (p *GitLabProvider) openDownload(ctx context.Context, target *url.URL, projectID string, authenticated bool) (io.ReadCloser, error) {
	for redirects := 0; ; redirects++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil || !validHTTPSURL(req.URL) {
			return nil, fmt.Errorf("GitLab download: %w", errUnsafeRedirect)
		}
		req.Header.Set("Accept", "application/octet-stream")
		client := p.storage
		if authenticated {
			client = p.apiHTTP
			if p.source.Token != "" {
				req.Header.Set("PRIVATE-TOKEN", p.source.Token)
			}
		}
		response, err := client.Do(req)
		if err != nil {
			return nil, safeRequestError(ctx, "GitLab", "download", err)
		}
		if authenticated && isAssetRedirect(response.StatusCode) {
			_ = response.Body.Close()
			next, err := response.Location()
			if redirects >= redirectLimit || err != nil || !validHTTPSURL(next) {
				return nil, fmt.Errorf("GitLab download: %w", errUnsafeRedirect)
			}
			if scoped := p.scopedAssetURL(next, projectID); scoped != nil {
				target = scoped
				continue
			}
			// Once handed to storage, every later request stays unauthenticated,
			// even if a signed URL redirects back to the API origin.
			target, authenticated = next, false
			continue
		}
		if response.StatusCode != http.StatusOK {
			_ = response.Body.Close()
			return nil, gitLabStatusError("download", response)
		}
		mediaType, _, _ := strings.Cut(response.Header.Get("Content-Type"), ";")
		if strings.EqualFold(strings.TrimSpace(mediaType), "text/html") {
			_ = response.Body.Close()
			return nil, errors.New("GitLab download: upstream returned HTML instead of an artifact")
		}
		if response.ContentLength > artifactSizeLimit {
			_ = response.Body.Close()
			return nil, errArtifactTooLarge
		}
		return &artifactDownload{body: response.Body, ctx: ctx, remaining: artifactSizeLimit, service: "GitLab"}, nil
	}
}

func isAssetRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func gitLabAssetURL(raw string) (*url.URL, bool) {
	target, err := url.Parse(raw)
	if err != nil || !validHTTPSURL(target) || strings.Contains(raw, "#") {
		return nil, false
	}
	return target, true
}

func sameHTTPSOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if u.Port() == "" {
			return "443"
		}
		return u.Port()
	}
	return a.Scheme == "https" && b.Scheme == "https" &&
		strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func positiveGitLabID(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

func cleanAssetPath(value string) bool {
	if value == "" || path.Clean(value) != value || strings.ContainsAny(value, "\\%") ||
		strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(value, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func escapeAssetPath(value string) string {
	parts := strings.Split(value, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
