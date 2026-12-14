package providers

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

const githubTestRepo = "/api/v3/repos/Owner/Repo"
const githubTestToken = "test-secret-token"

func TestGitHubRepository(t *testing.T) {
	tests := []struct {
		name, repoURL, apiURL, wantAPI string
	}{
		{"public", "https://GitHub.com/Owner/Repo", "", "https://api.github.com/"},
		{"suffix and slash", "https://github.com/Owner/Repo.git/", "", "https://api.github.com/"},
		{"enterprise", "https://git.example/Owner/Repo", "https://api.example:8443/api/v3", "https://api.example:8443/api/v3/"},
		{"enterprise custom ports", "https://127.0.0.1:9443/Owner/Repo", "https://[::1]:8443/api/v3", "https://[::1]:8443/api/v3/"},
		{"invalid repository port", "https://git.example:65536/Owner/Repo", "https://api.example/api/v3", ""},
		{"empty API port", "https://git.example/Owner/Repo", "https://api.example:/api/v3", ""},
		{"unbracketed IPv6 API", "https://git.example/Owner/Repo", "https://::1:8443/api/v3", ""},
		{"missing enterprise endpoint", "https://git.example/Owner/Repo", "", ""},
		{"custom cloud port", "https://github.com:8443/Owner/Repo", "", ""},
		{"extra segment", "https://github.com/Owner/Repo/releases", "", ""},
		{"escaped path", "https://github.com/Owner%2FRepo", "", ""},
		{"dot segment", "https://github.com/Owner/..", "", ""},
		{"empty repo", "https://github.com/Owner/.git", "", ""},
		{"git SSH syntax", "git@github.com:Owner/Repo.git", "", ""},
		{"plaintext repo", "http://github.com/Owner/Repo", "", ""},
		{"credentials", "https://x:test-secret@github.com/Owner/Repo", "", ""},
		{"query", "https://github.com/Owner/Repo?test-secret", "", ""},
		{"fragment", "https://github.com/Owner/Repo#", "", ""},
		{"plaintext API", "https://github.com/Owner/Repo", "http://api.example/api/v3", ""},
		{"API credentials", "https://github.com/Owner/Repo", "https://x:test-secret@api.example/api/v3", ""},
		{"API query", "https://github.com/Owner/Repo", "https://api.example/api/v3?test-secret", ""},
		{"ambiguous API path", "https://github.com/Owner/Repo", "https://api.example/api/../v3", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owner, repo, endpoint, err := githubRepository(tt.repoURL, tt.apiURL)
			if tt.wantAPI == "" {
				assertGitHubError(t, err, "GitHub")
				return
			}
			if err != nil || owner != "Owner" || repo != "Repo" || endpoint.String() != tt.wantAPI {
				t.Fatalf("unexpected repository resolution: owner=%q repo=%q API=%v err=%v", owner, repo, endpoint, err)
			}
		})
	}
}

func TestNewFactoryRegistersGitHub(t *testing.T) {
	factory, err := NewFactory()
	if err != nil {
		t.Fatal(err)
	}
	source := githubTestSource(config.Release)
	source.URL = "https://github.com/Owner/Repo"
	provider, err := factory.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.(*GitHubProvider); !ok {
		t.Fatalf("Create returned %T", provider)
	}
	_, err = factory.Create(config.Source{Type: config.HTTP})
	assertGitHubError(t, err, "no constructor")
}

func TestGitHubReleaseDiscovery(t *testing.T) {
	digest := strings.Repeat("AB", 32)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public API request contained credentials")
		}
		page := r.URL.Query().Get("page")
		switch r.URL.Path {
		case githubTestRepo + "/releases":
			if page == "1" {
				githubTestNextPage(w, r)
				fmt.Fprint(w, `[
					{"id":11,"tag_name":"v9.8","published_at":"2025-12-10T00:00:00Z"},
					{"id":12,"draft":true,"published_at":"2025-12-10T00:00:00Z"},
					{"id":13,"prerelease":true,"published_at":"2025-12-10T00:00:00Z"},
					{"id":14,"published_at":null}]`)
				return
			}
			fmt.Fprint(w, `[{"id":20,"tag_name":"Stable","published_at":"2025-11-10T00:00:00Z"}]`)
		case githubTestRepo + "/releases/11/assets":
			if page == "1" {
				githubTestNextPage(w, r)
				fmt.Fprintf(w, `[
					{"id":41,"name":"one-firefox.zip","size":0,"digest":"SHA256:%s","created_at":"2025-12-10T02:00:00Z"},
					{"id":42,"name":"two.xpi"},
					{"id":91,"name":"two-chrome.zip"},
					{"id":92,"name":"three.XPI"}]`, digest)
				return
			}
			fmt.Fprint(w, `[{"id":42,"name":"two.xpi"},{"id":43,"name":"three.xpi","digest":"sha256:malformed"}]`)
		case githubTestRepo + "/releases/20/assets":
			fmt.Fprint(w, `[{"id":51,"name":"four.xpi","size":12}]`)
		default:
			t.Errorf("unexpected release discovery route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	source := githubTestSource(config.Release)
	provider := githubTestProvider(t, source, server)
	artifacts, err := provider.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Artifact{
		{ID: "41", Name: "one-firefox.zip", SourceName: "Example", Version: "v9.8",
			Size: githubTestSize(0), SHA256: strings.ToLower(digest), CreatedAt: time.Date(2025, 12, 10, 2, 0, 0, 0, time.UTC)},
		{ID: "42", Name: "two.xpi", SourceName: "Example", Version: "v9.8"},
		{ID: "43", Name: "three.xpi", SourceName: "Example", Version: "v9.8"},
		{ID: "51", Name: "four.xpi", SourceName: "Example", Version: "Stable", Size: githubTestSize(12)},
	}
	if !reflect.DeepEqual(artifacts, want) {
		t.Errorf("artifacts = %+v, want %+v", artifacts, want)
	}
}

func TestGitHubActionsDiscovery(t *testing.T) {
	digest := strings.Repeat("C1", 32)
	var lookups atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+githubTestToken {
			t.Error("GitHub API did not receive expected token authentication")
		}
		switch r.URL.Path {
		case githubTestRepo + "/actions/artifacts":
			if r.URL.Query().Get("page") == "1" {
				githubTestNextPage(w, r)
				fmt.Fprintf(w, `{"artifacts":[
					{"id":1,"name":"Firefox","size_in_bytes":456,"digest":"sha256:%s","created_at":"2025-12-10T02:00:00Z","workflow_run":{"id":10}},
					{"id":3,"name":"firefox","workflow_run":{"id":30}},
					{"id":4,"name":"Firefox","expired":true,"workflow_run":{"id":40}},
					{"id":5,"name":"Firefox","expires_at":"2000-01-01T00:00:00Z","workflow_run":{"id":50}},
					{"id":6,"name":"Firefox","workflow_run":{"id":60}},
					{"id":7,"name":"Firefox","workflow_run":{"id":70}},
					{"id":8,"name":"Firefox","workflow_run":{"id":80}},
					{"id":9,"name":"Firefox","workflow_run":{"id":90}},
					{"id":11,"name":"Firefox","workflow_run":{"id":110}},
					{"id":12,"name":"Firefox"}]}`, digest)
				return
			}
			fmt.Fprint(w, `{"artifacts":[{"id":2,"name":"FirefoxESR","workflow_run":{"id":10}},{"id":1,"name":"Firefox","workflow_run":{"id":10}}]}`)
		default:
			id := strings.TrimPrefix(r.URL.Path, githubTestRepo+"/actions/runs/")
			status, conclusion, branch, repo, headID := "completed", "success", "Release/Main", "OWNER/REPO", 9
			switch id {
			case "10":
				lookups.Add(1)
			case "60":
				branch = "release/main"
			case "70":
				status = "in_progress"
			case "80":
				conclusion = "failure"
			case "90":
				headID = 10
			case "110":
				repo = "Other/Repo"
			default:
				t.Errorf("unexpected workflow lookup %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprintf(w, `{"id":%s,"status":%q,"conclusion":%q,"head_branch":%q,"repository":{"id":9,"full_name":%q},"head_repository":{"id":%d}}`,
				id, status, conclusion, branch, repo, headID)
		}
	}))
	defer server.Close()
	source := githubTestSource(config.Artifact)
	source.Token = githubTestToken
	provider := githubTestProvider(t, source, server)
	artifacts, err := provider.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Artifact{
		{ID: "1", Name: "Firefox", SourceName: "Example", Size: githubTestSize(456),
			SHA256: strings.ToLower(digest), CreatedAt: time.Date(2025, 12, 10, 2, 0, 0, 0, time.UTC)},
		{ID: "2", Name: "FirefoxESR", SourceName: "Example"},
	}
	if !reflect.DeepEqual(artifacts, want) || lookups.Load() != 1 {
		t.Errorf("artifacts = %+v, want %+v. Successful workflow lookups = %d, want 1", artifacts, want, lookups.Load())
	}
}

func TestGitHubDownloadSignedStorage(t *testing.T) {
	for _, mode := range []config.SourceMode{config.Release, config.Artifact} {
		t.Run(string(mode), func(t *testing.T) {
			storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
					t.Error("storage request contained credentials or a referrer")
				}
				switch r.URL.Path {
				case "/signed":
					if r.URL.Query().Get("sig") != "test-secret-signature" {
						t.Error("signature query was not preserved")
					}
					http.Redirect(w, r, "/file", http.StatusTemporaryRedirect)
				case "/file":
					fmt.Fprint(w, "artifact bytes")
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer storage.Close()
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != githubTestDownloadPath(mode) || r.Header.Get("Authorization") != "Bearer "+githubTestToken {
					t.Error("unexpected download API path or authentication")
				}
				if mode == config.Release && r.Header.Get("Accept") != "application/octet-stream" {
					t.Error("release API did not request binary content")
				}
				w.Header().Set("Location", storage.URL+"/signed?sig=test-secret-signature")
				w.WriteHeader(http.StatusFound)
			}))
			defer api.Close()
			source := githubTestSource(mode)
			source.Token = githubTestToken
			provider := githubTestProvider(t, source, api, storage)
			body, err := provider.Download(t.Context(), Artifact{ID: "19", SourceName: "eXAMPLE"})
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			got, err := io.ReadAll(body)
			if err != nil || string(got) != "artifact bytes" {
				t.Fatalf("unexpected download: %q, %v", got, err)
			}
		})
	}
}

func TestGitHubDownloadStreamsAndCancels(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != githubTestDownloadPath(config.Release) {
			t.Errorf("unexpected download path %s", r.URL.Path)
		}
		fmt.Fprint(w, "first chunk")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	provider := githubTestProvider(t, githubTestSource(config.Release), server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body, err := provider.Download(ctx, Artifact{ID: "19", SourceName: "Example"})
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	chunk := make([]byte, len("first chunk"))
	if _, err := io.ReadFull(body, chunk); err != nil || string(chunk) != "first chunk" {
		t.Fatalf("unexpected streamed chunk: %q, %v", chunk, err)
	}
	cancel()
	if _, err := body.Read(chunk); !errors.Is(err, context.Canceled) {
		t.Errorf("Read error = %v, want context cancellation", err)
	}
}

func TestGitHubRejectsDownloadInputBeforeNetwork(t *testing.T) {
	provider, err := NewGitHubProvider(githubTestSource(config.Release))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		artifact Artifact
		want     string
	}{
		{Artifact{ID: "19", SourceName: "different"}, "another source"},
		{Artifact{ID: "https://example.org/test-secret", SourceName: "Example"}, "invalid artifact identifier"},
		{Artifact{ID: "0", SourceName: "Example"}, "invalid artifact identifier"},
		{Artifact{ID: "-19", SourceName: "Example"}, "invalid artifact identifier"},
		{Artifact{ID: "+19", SourceName: "Example"}, "invalid artifact identifier"},
		{Artifact{ID: "019", SourceName: "Example"}, "invalid artifact identifier"},
		{Artifact{ID: "9223372036854775808", SourceName: "Example"}, "invalid artifact identifier"},
		{Artifact{ID: "19", SourceName: "Example", Size: githubTestSize(artifactSizeLimit + 1)}, "size limit"},
	}
	for _, tt := range tests {
		body, err := provider.Download(t.Context(), tt.artifact)
		if body != nil {
			body.Close()
			t.Error("unexpected download for invalid input")
		}
		assertGitHubError(t, err, tt.want)
	}
}

func TestGitHubRedirectErrorsDoNotExposeURLs(t *testing.T) {
	for _, kind := range []string{"initial downgrade", "storage downgrade", "storage loop", "storage forbidden",
		"API cross-origin redirect", "release permanent cross-origin redirect"} {
		t.Run(kind, func(t *testing.T) {
			const downgrade = "http://example.invalid/test-secret-downgrade"
			store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
					t.Error("unexpected credentials or referrer on storage request")
				}
				switch kind {
				case "storage downgrade":
					w.Header().Set("Location", downgrade)
					w.WriteHeader(http.StatusFound)
				case "storage loop":
					w.Header().Set("Location", r.URL.RequestURI())
					w.WriteHeader(http.StatusTemporaryRedirect)
				case "storage forbidden":
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, "test-secret-body")
				default:
					t.Error("request reached an unexpected host")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer store.Close()
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				location := store.URL + "/signed?sig=test-secret-value"
				status := http.StatusFound
				if kind == "initial downgrade" {
					location = downgrade
				}
				if kind == "API cross-origin redirect" {
					status = http.StatusTemporaryRedirect
				}
				if kind == "release permanent cross-origin redirect" {
					status = http.StatusMovedPermanently
				}
				w.Header().Set("Location", location)
				w.WriteHeader(status)
			}))
			defer api.Close()
			source := githubTestSource(config.Artifact)
			if kind == "release permanent cross-origin redirect" {
				source.Mode = config.Release
			}
			source.Token = githubTestToken
			provider := githubTestProvider(t, source, api, store)
			if kind == "API cross-origin redirect" {
				_, err := provider.Discover(t.Context())
				assertGitHubError(t, err, "unsafe redirect")
				return
			}
			body, err := provider.Download(t.Context(), Artifact{ID: "19", SourceName: "Example"})
			if body != nil {
				body.Close()
				t.Error("failed redirect unexpectedly returned a body")
			}
			want := "unsafe redirect"
			if kind == "storage forbidden" {
				want = "insufficient permissions (HTTP 403)"
			}
			if kind == "release permanent cross-origin redirect" {
				want = "invalid upstream response"
			}
			assertGitHubError(t, err, want)
		})
	}
}

func TestGitHubAPIErrorCategories(t *testing.T) {
	tests := []struct {
		status int
		header string
		want   string
	}{
		{401, "", "authentication failed (HTTP 401)"},
		{403, "", "insufficient permissions (HTTP 403)"},
		{403, "X-RateLimit-Remaining", "rate limited (HTTP 403)"},
		{404, "", "not found or expired (HTTP 404)"},
		{410, "", "not found or expired (HTTP 410)"},
		{429, "", "rate limited (HTTP 429)"},
		{429, "X-RateLimit-Remaining", "rate limited (HTTP 429)"},
		{500, "", "unexpected upstream response (HTTP 500)"},
		{200, "", "invalid upstream response (HTTP 200)"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.header != "" {
					w.Header().Set(tt.header, "0")
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, `{"message":"test-secret-upstream"}`)
			}))
			defer server.Close()
			source := githubTestSource(config.Release)
			source.Token = githubTestToken
			provider := githubTestProvider(t, source, server)
			_, err := provider.Discover(t.Context())
			assertGitHubError(t, err, tt.want)
			if tt.status != http.StatusOK {
				_, err := provider.Download(t.Context(), Artifact{ID: "19", SourceName: "Example"})
				assertGitHubError(t, err, tt.want)
			}
		})
	}
}

func TestGitHubDiscoveryNetworkFailureAndCancellation(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	provider := githubTestProvider(t, githubTestSource(config.Release), server)
	server.Close()
	_, err := provider.Discover(t.Context())
	assertGitHubError(t, err, "network failure")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := provider.Discover(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Discover error = %v, want context cancellation", err)
	}
}

func TestGitHubDownloadReadLimit(t *testing.T) {
	for _, data := range []string{"abc", "abcd"} {
		reader := &artifactDownload{body: io.NopCloser(strings.NewReader(data)), ctx: t.Context(), remaining: 3, service: "GitHub"}
		got, err := io.ReadAll(reader)
		if string(got) != "abc" || (data == "abc" && err != nil) || (data == "abcd" && !errors.Is(err, errArtifactTooLarge)) {
			t.Errorf("bounded read %q = %q, %v", data, got, err)
		}
	}
}

func githubTestSource(mode config.SourceMode) config.Source {
	return config.Source{
		Name: "Example", Type: config.GitHub, Mode: mode, URL: "https://github.com/Owner/Repo",
		Branch: "Release/Main", Files: []string{"*-firefox.zip", "one-*.zip", "*.xpi"},
		Artifacts: []string{"Firefox", "FirefoxESR"}, Enabled: true,
	}
}

func githubTestProvider(t *testing.T, source config.Source, api *httptest.Server, additional ...*httptest.Server) Provider {
	t.Helper()
	roots := x509.NewCertPool()
	for _, server := range append([]*httptest.Server{api}, additional...) {
		roots.AddCert(server.Certificate())
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(transport.CloseIdleConnections)
	source.APIURL = api.URL + "/api/v3"
	provider, err := newGitHubProvider(source, transport)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func githubTestNextPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Link", fmt.Sprintf(`<https://%s%s?page=2>; rel="next"`, r.Host, r.URL.Path))
}

func githubTestDownloadPath(mode config.SourceMode) string {
	if mode == config.Release {
		return githubTestRepo + "/releases/assets/19"
	}
	return githubTestRepo + "/actions/artifacts/19/zip"
}

func githubTestSize(size int64) *int64 {
	return &size
}

func assertGitHubError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q", want)
	}
	if strings.Contains(err.Error(), "test-secret") || strings.Contains(err.Error(), "https://") || strings.Contains(err.Error(), "http://") {
		t.Fatal("error exposed an upstream value or URL")
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

func TestGitHubIncompleteDiscovery(t *testing.T) {
	for _, body := range []string{"null", "[null]", `{"total_count":2,"artifacts":[]}`} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
		defer server.Close()
		mode := config.Release
		if strings.HasPrefix(body, "{") {
			mode = config.Artifact
		}
		provider := githubTestProvider(t, githubTestSource(mode), server)
		if _, err := provider.Discover(t.Context()); err == nil {
			t.Fatal("incomplete discovery succeeded", body)
		}
	}
}
