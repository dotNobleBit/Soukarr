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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

const (
	gitLabTestProject = "/api/v4/projects/Group%2FSubGroup%2FProject"
	gitLabTestNumeric = "/api/v4/projects/123"
	gitLabTestToken   = "fixture-secret-token"
)

func TestGitLabProjectURLs(t *testing.T) {
	tests := []struct {
		name, repo, api, wantProject, wantAPI string
	}{
		{"public", "https://gitlab.com/Group/SubGroup/Project.git/", "", "Group/SubGroup/Project", "https://gitlab.com/api/v4"},
		{"private host and port", "https://git.example:8443/Group/Project", "https://git.example:8443/api/v4/", "Group/Project", "https://git.example:8443/api/v4"},
		{"relative installation root", "https://git.example/gitlab/Group/Sub/Project", "https://git.example/gitlab/api/v4", "Group/Sub/Project", "https://git.example/gitlab/api/v4"},
		{"custom port without API", "https://gitlab.com:8443/Group/Project", "", "", ""},
		{"self-managed without API", "https://git.example/Group/Project", "", "", ""},
		{"missing namespace", "https://gitlab.com/Project", "", "", ""},
		{"web action", "https://gitlab.com/Group/Project/-/releases", "", "", ""},
		{"double slash", "https://gitlab.com/Group//Project", "", "", ""},
		{"escaped slash", "https://gitlab.com/Group%2FProject", "", "", ""},
		{"dot segments", "https://gitlab.com/Group/../Project", "", "", ""},
		{"credentials", "https://user:fixture-secret@gitlab.com/Group/Project", "", "", ""},
		{"query", "https://gitlab.com/Group/Project?fixture-secret", "", "", ""},
		{"plain HTTP API", "https://git.example/Group/Project", "http://git.example/api/v4", "", ""},
		{"incorrect API version", "https://git.example/Group/Project", "https://git.example/api/v3", "", ""},
		{"out-of-range port", "https://git.example/Group/Project", "https://git.example:65536/api/v4", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, endpoint, project, err := gitLabProjectURLs(tt.repo, tt.api)
			if tt.wantAPI == "" {
				assertGitLabError(t, err, "GitLab")
				return
			}
			if err != nil || project != tt.wantProject || endpoint.String() != tt.wantAPI {
				t.Fatalf("project %q, endpoint %v, error %v", project, endpoint, err)
			}
		})
	}
}

func TestNewFactoryRegistersGitLab(t *testing.T) {
	factory, err := NewFactory()
	if err != nil {
		t.Fatal(err)
	}
	source := gitLabSource(config.Release, "https://gitlab.com", "")
	source.APIURL = ""
	provider, err := factory.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.(*GitLabProvider); !ok {
		t.Fatalf("Create returned %T", provider)
	}
}

func TestGitLabReleaseDiscovery(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("public request sent a token")
		}
		if r.URL.EscapedPath() != gitLabTestProject+"/releases" {
			t.Errorf("unexpected API path: %s", r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("Link", `<https://ignored.invalid/upstream?page=2>; rel="next"`)
			fmt.Fprint(w, `[
				{"tag_name":"v1.2/Stable","released_at":"2024-01-02T00:00:00Z","created_at":"2024-01-01T00:00:00Z",
				 "assets":{"sources":[{"format":"zip","url":"https://assets.example/source.zip"}],"links":[
					{"id":1,"name":"one-firefox.zip","url":"https://assets.example/one.zip?sig=fixture-secret"},
					{"id":2,"name":"two.xpi","url":"https://assets.example/two.xpi"},
					{"id":3,"name":"three-chrome.zip","url":"https://assets.example/three.zip"},
					{"id":4,"name":"insecure.xpi","url":"http://assets.example/four.xpi"}]}},
				{"tag_name":"upcoming","upcoming_release":true,"released_at":"2024-01-02T00:00:00Z",
				 "assets":{"links":[{"id":5,"name":"upcoming.xpi","url":"https://assets.example/five.xpi"}]}},
				{"tag_name":"future","released_at":"2099-01-02T00:00:00Z",
				 "assets":{"links":[{"id":6,"name":"future.xpi","url":"https://assets.example/six.xpi"}]}}]`)
		case "2":
			fmt.Fprint(w, `[
				{"tag_name":"v1.2/Stable","released_at":"2024-01-02T00:00:00Z",
				 "assets":{"links":[{"id":1,"name":"one-firefox.zip","url":"https://assets.example/one.zip"}]}},
				{"tag_name":"v2-rc","released_at":"2024-01-02T00:00:00Z",
				 "assets":{"links":[{"id":7,"name":"seven.xpi","url":"https://assets.example/seven.xpi"}]}}]`)
		default:
			t.Error("unexpected release page")
		}
	}))
	defer server.Close()
	p := gitLabTLSProvider(t, config.Release, "", server)
	got, err := p.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Artifact{
		{ID: "djEuMi9TdGFibGU:1", Name: "one-firefox.zip", SourceName: "Example", Version: "v1.2/Stable",
			CreatedAt: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "djEuMi9TdGFibGU:2", Name: "two.xpi", SourceName: "Example", Version: "v1.2/Stable",
			CreatedAt: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "djItcmM:7", Name: "seven.xpi", SourceName: "Example", Version: "v2-rc"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("release artifacts = %+v, want %+v", got, want)
	}
}

func TestGitLabJobDiscovery(t *testing.T) {
	var projectLookups, firstPipelinePages, secondPipelinePages atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != gitLabTestToken {
			t.Error("missing PRIVATE-TOKEN on GitLab API")
		}
		page := r.URL.Query().Get("page")
		switch r.URL.EscapedPath() {
		case gitLabTestProject:
			projectLookups.Add(1)
			fmt.Fprint(w, `{"id":123,"path_with_namespace":"Group/SubGroup/Project"}`)
		case gitLabTestNumeric + "/pipelines":
			if r.URL.Query().Get("status") != "success" || r.URL.Query().Get("ref") != "Release/Main" {
				t.Error("incorrect GitLab pipeline filters")
			}
			if page == "1" {
				w.Header().Set("X-Next-Page", "2")
				fmt.Fprint(w, `[
					{"id":11,"project_id":123,"status":"success","ref":"Release/Main"},
					{"id":12,"project_id":123,"status":"success","ref":"release/main"},
					{"id":13,"project_id":456,"status":"success","ref":"Release/Main"},
					{"id":14,"project_id":123,"status":"failed","ref":"Release/Main"}]`)
				return
			}
			fmt.Fprint(w, `[{"id":11,"project_id":123,"status":"success","ref":"Release/Main"},
				{"id":20,"project_id":123,"status":"success","ref":"Release/Main"}]`)
		case gitLabTestNumeric + "/pipelines/11/jobs":
			firstPipelinePages.Add(1)
			if r.URL.Query().Get("include_retried") != "false" {
				t.Error("retried jobs were not explicitly excluded")
			}
			if page == "1" {
				w.Header().Set("X-Next-Page", "2")
				fmt.Fprint(w, `[
					{"id":301,"name":"build-firefox","status":"success","artifacts_file":{"filename":"old.zip"}},
					{"id":302,"name":"build-firefox-pro","status":"failed","artifacts_file":{"filename":"failed.zip"}},
					{"id":303,"name":"Build-Firefox","status":"success","artifacts_file":{"filename":"wrong-case.zip"}},
					{"id":306,"name":"build-extra","status":"success","artifacts_file":{"filename":"expired.zip"},"artifacts_expire_at":"2000-01-01T00:00:00Z"}]`)
				return
			}
			fmt.Fprint(w, `[
				{"id":304,"name":"build-firefox","status":"success","ref":"Release/Main","artifacts_file":{"filename":"current.zip","size":42},
				 "created_at":"2024-01-02T00:00:00Z","pipeline":{"id":11,"project_id":123}},
				{"id":201,"name":"build-firefox-pro","status":"success","artifacts_file":{"filename":"older-pro.zip"}}]`)
		case gitLabTestNumeric + "/pipelines/20/jobs":
			secondPipelinePages.Add(1)
			fmt.Fprint(w, `[
				{"id":401,"name":"build-firefox-pro","status":"success","artifacts":[{"file_type":"archive","filename":"pro.zip"}]},
				{"id":402,"name":"build-firefox","status":"success","tag":true,"artifacts_file":{"filename":"tag.zip"}},
				{"id":403,"name":"build-extra","status":"success","artifacts":[{"file_type":"trace","filename":"trace.log"}]},
				{"id":404,"name":"build-extra","status":"success","pipeline":{"project_id":999},"artifacts_file":{"filename":"foreign.zip"}}]`)
		default:
			t.Errorf("unexpected jobs request %s", r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	p := gitLabTLSProvider(t, config.Artifact, gitLabTestToken, server)
	got, err := p.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	size := int64(42)
	want := []Artifact{
		{ID: "304", SourceName: "Example", Name: "current.zip", Size: &size, CreatedAt: time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)},
		{ID: "401", SourceName: "Example", Name: "pro.zip"},
	}
	if !reflect.DeepEqual(got, want) || projectLookups.Load() != 1 || firstPipelinePages.Load() != 2 || secondPipelinePages.Load() != 1 {
		t.Errorf("job artifacts = %+v, want %+v, API call counts = %d/%d/%d", got, want,
			projectLookups.Load(), firstPipelinePages.Load(), secondPipelinePages.Load())
	}
}

func TestGitLabReleaseDownloads(t *testing.T) {
	for _, kind := range []string{"external", "registry", "direct endpoint", "web job artifact", "external auth required"} {
		t.Run(kind, func(t *testing.T) {
			var externalHits, registryHits, directHits, jobHits atomic.Int32
			var api *httptest.Server
			storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				externalHits.Add(1)
				assertNoGitLabCredentials(t, r)
				if kind == "external auth required" {
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, "fixture-secret response")
					return
				}
				if r.URL.Query().Get("sig") != "fixture-secret-signature" {
					t.Error("signed storage query was lost")
				}
				http.Redirect(w, r, api.URL+"/storage-return", http.StatusTemporaryRedirect)
			}))
			defer storage.Close()
			api = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const registryPath = gitLabTestNumeric + "/packages/generic/extension/1/build.xpi"
				if r.URL.Path == "/storage-return" {
					assertNoGitLabCredentials(t, r)
					fmt.Fprint(w, "artifact bytes")
					return
				}
				if r.Header.Get("PRIVATE-TOKEN") != gitLabTestToken {
					t.Error("GitLab API did not get the configured token")
				}
				switch r.URL.EscapedPath() {
				case gitLabTestProject + "/releases/v1%2Fstable/assets/links/4":
					target, direct := storage.URL+"/signed?sig=fixture-secret-signature", ""
					switch kind {
					case "registry":
						target = api.URL + registryPath
					case "direct endpoint":
						target = api.URL + registryPath
						direct = api.URL + "/Group/SubGroup/Project/-/releases/v1%2Fstable/downloads/bin/Build.xpi"
					case "web job artifact":
						target = api.URL + "/Group/SubGroup/Project/-/jobs/23/artifacts/raw/bin/Build.xpi"
					}
					fmt.Fprintf(w, `{"id":4,"name":"build.xpi","url":%q,"direct_asset_url":%q}`, target, direct)
				case gitLabTestProject:
					fmt.Fprint(w, `{"id":123,"path_with_namespace":"Group/SubGroup/Project"}`)
				case gitLabTestNumeric + "/releases/v1%2Fstable/downloads/bin/Build.xpi":
					directHits.Add(1)
					http.Redirect(w, r, registryPath, http.StatusFound)
				case registryPath:
					registryHits.Add(1)
					http.Redirect(w, r, storage.URL+"/signed?sig=fixture-secret-signature", http.StatusFound)
				case gitLabTestNumeric + "/jobs/23/artifacts/bin/Build.xpi":
					jobHits.Add(1)
					fmt.Fprint(w, "artifact bytes")
				default:
					t.Errorf("unexpected asset route %s", r.URL.EscapedPath())
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer api.Close()
			p := gitLabTLSProvider(t, config.Release, gitLabTestToken, api, storage)
			body, err := p.Download(t.Context(), Artifact{ID: "djEvc3RhYmxl:4", SourceName: "eXAMPLE"})
			if kind == "external auth required" {
				assertGitLabError(t, err, "authentication failed (HTTP 401)")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			got, err := io.ReadAll(body)
			if err != nil || string(got) != "artifact bytes" {
				t.Fatalf("download = %q, %v", got, err)
			}
			if kind != "web job artifact" && externalHits.Load() != 1 {
				t.Error("expected one storage request")
			}
			if kind == "registry" && registryHits.Load() != 1 ||
				kind == "direct endpoint" && (directHits.Load() != 1 || registryHits.Load() != 1) ||
				kind == "web job artifact" && jobHits.Load() != 1 {
				t.Error("expected project-scoped download endpoint was not used")
			}
		})
	}
}

func TestGitLabJobDownloadStreamsAndCancels(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != gitLabTestProject+"/jobs/19/artifacts" || r.Header.Get("PRIVATE-TOKEN") != gitLabTestToken {
			t.Error("expected project-scoped authenticated job download")
		}
		fmt.Fprint(w, "first chunk")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	p := gitLabTLSProvider(t, config.Artifact, gitLabTestToken, server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body, err := p.Download(ctx, Artifact{ID: "19", SourceName: "Example"})
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	chunk := make([]byte, len("first chunk"))
	if _, err := io.ReadFull(body, chunk); err != nil || string(chunk) != "first chunk" {
		t.Fatalf("streamed chunk = %q, %v", chunk, err)
	}
	cancel()
	if _, err := body.Read(chunk); !errors.Is(err, context.Canceled) {
		t.Errorf("Read error = %v, want context cancellation", err)
	}
}

func TestGitLabRejectsUnsafeDownloadInputs(t *testing.T) {
	for _, tt := range []struct {
		mode             config.SourceMode
		id, source, want string
	}{
		{config.Artifact, "19", "other", "another source"},
		{config.Artifact, "../19", "Example", "invalid job artifact identifier"},
		{config.Artifact, "0", "Example", "invalid job artifact identifier"},
		{config.Release, "djEvc3RhYmxl:0", "Example", "invalid release asset identifier"},
		{config.Release, "Li4:4", "Example", "invalid release asset identifier"},
		{config.Release, "https://fixture-secret", "Example", "invalid release asset identifier"},
	} {
		t.Run(tt.want+"/"+tt.id, func(t *testing.T) {
			p, err := NewGitLabProvider(gitLabSource(tt.mode, "https://gitlab.com", gitLabTestToken))
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Download(t.Context(), Artifact{ID: tt.id, SourceName: tt.source})
			assertGitLabError(t, err, tt.want)
		})
	}
}

func TestGitLabDownloadSecurityAndErrors(t *testing.T) {
	for _, tt := range []struct {
		name           string
		status         int
		location, want string
	}{
		{"plain HTTP redirect", 302, "http://fixture-secret.invalid/asset", "unsafe redirect"},
		{"embedded credentials", 302, "https://user:fixture-secret@host.invalid/asset", "unsafe redirect"},
		{"forbidden", 403, "", "insufficient permissions (HTTP 403)"},
		{"missing", 404, "", "not found or expired (HTTP 404)"},
		{"rate limit", 429, "", "rate limited (HTTP 429)"},
		{"too large", 200, "", "size limit"},
		{"login page", 200, "", "returned HTML"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.location != "" {
					w.Header().Set("Location", tt.location)
				}
				if tt.name == "too large" {
					w.Header().Set("Content-Length", strconv.Itoa(artifactSizeLimit+1))
				}
				if tt.name == "login page" {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, "fixture-secret body")
			}))
			defer server.Close()
			p := gitLabTLSProvider(t, config.Artifact, gitLabTestToken, server)
			_, err := p.Download(t.Context(), Artifact{ID: "19", SourceName: "Example"})
			assertGitLabError(t, err, tt.want)
		})
	}
}

func TestGitLabDeclinesMetadataRedirectAndBoundsStorageLoop(t *testing.T) {
	var hits atomic.Int32
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		assertNoGitLabCredentials(t, r)
		http.Redirect(w, r, "/loop?sig=fixture-secret", http.StatusTemporaryRedirect)
	}))
	defer storage.Close()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/loop?sig=fixture-secret", http.StatusFound)
	}))
	defer api.Close()
	p := gitLabTLSProvider(t, config.Release, gitLabTestToken, api, storage)
	_, err := p.Discover(t.Context())
	assertGitLabError(t, err, "HTTP 302")
	if hits.Load() != 0 {
		t.Fatal("metadata API followed cross-origin redirect")
	}
	p = gitLabTLSProvider(t, config.Artifact, gitLabTestToken, api, storage)
	_, err = p.Download(t.Context(), Artifact{ID: "19", SourceName: "Example"})
	assertGitLabError(t, err, "redirect limit")
	if hits.Load() != redirectLimit+1 {
		t.Errorf("storage received %d calls, want %d", hits.Load(), redirectLimit+1)
	}
}

func TestGitLabUnscopedAssetRedirectDoesNotReceiveToken(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case gitLabTestProject + "/jobs/19/artifacts":
			if r.Header.Get("PRIVATE-TOKEN") != gitLabTestToken {
				t.Error("project-scoped job request did not receive the token")
			}
			http.Redirect(w, r, "/api/v4/projects/999/packages/generic/extension/1/file.xpi", http.StatusFound)
		case "/api/v4/projects/999/packages/generic/extension/1/file.xpi":
			assertNoGitLabCredentials(t, r)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected path: %s", r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	p := gitLabTLSProvider(t, config.Artifact, gitLabTestToken, server)
	_, err := p.Download(t.Context(), Artifact{ID: "19", SourceName: "Example"})
	assertGitLabError(t, err, "authentication failed (HTTP 401)")
}

func gitLabSource(mode config.SourceMode, base, token string) config.Source {
	return config.Source{
		Name: "Example", Type: config.GitLab, Mode: mode, URL: base + "/Group/SubGroup/Project.git/",
		APIURL: base + "/api/v4", Token: token, Branch: "Release/Main",
		Files: []string{"*.xpi", "*-firefox.zip", "one-*.zip"}, Artifacts: []string{"build-firefox", "build-firefox-pro", "build-extra"},
	}
}

func gitLabTLSProvider(t *testing.T, mode config.SourceMode, token string, api *httptest.Server, additional ...*httptest.Server) Provider {
	t.Helper()
	roots := x509.NewCertPool()
	for _, server := range append([]*httptest.Server{api}, additional...) {
		roots.AddCert(server.Certificate())
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(transport.CloseIdleConnections)
	p, err := newGitLabProvider(gitLabSource(mode, api.URL, token), transport)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func assertNoGitLabCredentials(t *testing.T, r *http.Request) {
	t.Helper()
	for _, header := range []string{"PRIVATE-TOKEN", "Authorization", "JOB-TOKEN", "DEPLOY-TOKEN", "Cookie", "Referer"} {
		if r.Header.Get(header) != "" {
			t.Errorf("storage request contained %s", header)
		}
	}
}

func assertGitLabError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q", want)
	}
	if strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), "://") {
		t.Fatal("error included an upstream URL or sensitive information")
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

func TestGitLabIncompleteDiscovery(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Total-Pages", "2")
		fmt.Fprint(w, "[]")
	}))
	defer server.Close()
	provider := gitLabTLSProvider(t, config.Release, "", server)
	if _, err := provider.Discover(t.Context()); err == nil {
		t.Fatal("missing page was accepted")
	}
}
