package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/go-github/v93/github"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

func githubClients(endpoint *url.URL, token string, transport http.RoundTripper) (*github.Client, *http.Client, error) {
	apiHTTP := &http.Client{
		Transport: apiOriginTransport{origin: endpoint.Host, base: transport},
		Timeout:   apiTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > redirectLimit {
				return errUnsafeRedirect
			}
			return nil
		},
	}
	base := endpoint.String()
	// Both configured go-github origins are the same. WithAuthToken injects the
	// token at transport level only on those origins, including API redirects.
	options := []github.ClientOptionsFunc{
		github.WithHTTPClient(apiHTTP),
		github.WithURLs(&base, &base),
		github.WithRateLimitRedirectionalEndpoints(),
	}
	if token != "" {
		options = append(options, github.WithAuthToken(token))
	}
	api, err := github.NewClient(options...)
	if err != nil {
		return nil, nil, errors.New("could not configure GitHub API client")
	}

	return api, storageClient(transport), nil
}

func (p *GitHubProvider) Download(ctx context.Context, artifact Artifact) (io.ReadCloser, error) {
	if !strings.EqualFold(p.name, artifact.SourceName) {
		return nil, errors.New("GitHub download: artifact belongs to another source")
	}
	id, err := strconv.ParseInt(artifact.ID, 10, 64)
	if err != nil || id <= 0 || artifact.ID != strconv.FormatInt(id, 10) {
		return nil, errors.New("GitHub download: invalid artifact identifier")
	}
	if artifact.Size != nil && *artifact.Size > artifactSizeLimit {
		return nil, errArtifactTooLarge
	}

	var body io.ReadCloser
	var destination string
	if p.mode == config.Release {
		// A nil follow client returns the signed URL instead of fetching it.
		body, destination, err = p.api.Repositories.DownloadReleaseAsset(ctx, p.owner, p.repo, id, nil)
		if err != nil {
			return nil, githubError(ctx, "download release asset", nil, err)
		}
	} else {
		// Do not follow permanent redirects inside the Actions helper. Its
		// first 302 is the handoff from the API to the storage client.
		location, response, err := p.api.Actions.DownloadArtifact(ctx, p.owner, p.repo, id, 0)
		if err != nil {
			return nil, githubError(ctx, "download Actions artifact", response, err)
		}
		destination = location.String()
	}
	if body == nil {
		body, err = p.downloadStorage(ctx, destination)
		if err != nil {
			return nil, err
		}
	}
	return &artifactDownload{body: body, ctx: ctx, remaining: artifactSizeLimit, service: "GitHub"}, nil
}

func (p *GitHubProvider) downloadStorage(ctx context.Context, destination string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, destination, nil)
	if err != nil || !validHTTPSURL(req.URL) {
		return nil, fmt.Errorf("GitHub storage download: %w", errUnsafeRedirect)
	}
	resp, err := p.storage.Do(req)
	if err != nil {
		return nil, githubError(ctx, "storage download", nil, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, githubStatusError("storage download", resp)
	}
	if resp.ContentLength > artifactSizeLimit {
		_ = resp.Body.Close()
		return nil, errArtifactTooLarge
	}
	return resp.Body, nil
}

// githubError retains only safe status and error categories from upstream.
func githubError(ctx context.Context, operation string, response *github.Response, err error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("GitHub %s: %w", operation, ctx.Err())
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("GitHub %s: %w", operation, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("GitHub %s: %w", operation, context.DeadlineExceeded)
	case errors.Is(err, errUnsafeRedirect):
		return fmt.Errorf("GitHub %s: %w", operation, errUnsafeRedirect)
	}

	if rateLimit, ok := errors.AsType[*github.RateLimitError](err); ok {
		return githubRateLimitError(operation, rateLimit.Response)
	}
	if rateLimit, ok := errors.AsType[*github.AbuseRateLimitError](err); ok {
		return githubRateLimitError(operation, rateLimit.Response)
	}
	if response != nil && response.Response != nil {
		return githubStatusError(operation, response.Response)
	}
	if apiError, ok := errors.AsType[*github.ErrorResponse](err); ok && apiError.Response != nil {
		return githubStatusError(operation, apiError.Response)
	}
	if authError, ok := errors.AsType[*github.TwoFactorAuthError](err); ok && authError.Response != nil {
		return githubStatusError(operation, authError.Response)
	}
	if redirect, ok := errors.AsType[*github.RedirectionError](err); ok && redirect.Response != nil {
		return githubStatusError(operation, redirect.Response)
	}
	return safeRequestError(ctx, "GitHub", operation, err)
}

func githubRateLimitError(operation string, response *http.Response) error {
	if response != nil && (response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests) {
		return fmt.Errorf("GitHub %s: %w (HTTP %d)", operation, ErrRateLimited, response.StatusCode)
	}
	return fmt.Errorf("GitHub %s: %w", operation, ErrRateLimited)
}

func githubStatusError(operation string, response *http.Response) error {
	category := errors.New("unexpected upstream response")
	switch response.StatusCode {
	case http.StatusUnauthorized:
		category = ErrAuthentication
	case http.StatusForbidden:
		category = ErrPermissions
		if response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "" {
			category = ErrRateLimited
		}
	case http.StatusNotFound, http.StatusGone:
		category = errors.New("repository or artifact not found or expired")
	case http.StatusTooManyRequests:
		category = ErrRateLimited
	default:
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			category = errors.New("invalid upstream response")
		}
	}
	return fmt.Errorf("GitHub %s: %w (HTTP %d)", operation, category, response.StatusCode)
}
