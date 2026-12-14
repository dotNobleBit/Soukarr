package synchronizer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

type fakeProvider struct {
	artifacts []providers.Artifact
	contents  map[string][]byte
	downloads atomic.Int32
	discover  func(context.Context) ([]providers.Artifact, error)
	download  func(context.Context, providers.Artifact) (io.ReadCloser, error)
}

func (p *fakeProvider) Discover(ctx context.Context) ([]providers.Artifact, error) {
	if p.discover != nil {
		return p.discover(ctx)
	}
	return p.artifacts, nil
}

func (p *fakeProvider) Download(ctx context.Context, artifact providers.Artifact) (io.ReadCloser, error) {
	p.downloads.Add(1)
	if p.download != nil {
		return p.download(ctx, artifact)
	}
	return io.NopCloser(bytes.NewReader(p.contents[artifact.ID])), nil
}

func source(name string) config.Source {
	return config.Source{
		Name: name, Type: config.GitHub, Mode: config.Release, Enabled: true,
		URL: "https://github.com/example/" + name, Token: "test-fixture-secret",
	}
}

func descriptor(source config.Source, id string, raw []byte) providers.Artifact {
	size := int64(len(raw))
	return providers.Artifact{ID: id, SourceName: source.Name, Version: "upstream-tag",
		Size: &size, SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
}

func syntheticZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, contents := range files {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func xpiBytes(t *testing.T, id, version string) []byte {
	t.Helper()
	manifest := fmt.Sprintf(`{"manifest_version":3,"name":%q,"version":%q,"browser_specific_settings":{"gecko":{"id":%q}}}`, id, version, id)
	return syntheticZIP(t, map[string][]byte{"manifest.json": []byte(manifest)})
}

func setup(t *testing.T, byName map[string]*fakeProvider) *Service {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	svc := &Service{RuntimeDir: t.TempDir(),
		Create: func(source config.Source) (providers.Provider, error) {
			if p := byName[source.Name]; p != nil {
				return p, nil
			}
			return nil, errors.New("unexpected source test-fixture-secret")
		},
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

type catalogueItem struct {
	ID        string
	GeckoID   *string `json:"gecko_id"`
	Version   string
	Published time.Time `json:"published_at"`
	Download  struct {
		URL    string
		SHA256 string
	}
}

func TestSynchronizeWithoutGeckoID(t *testing.T) {
	src := source("Tool")
	var logs bytes.Buffer
	provider := &fakeProvider{contents: make(map[string][]byte)}
	svc := setup(t, map[string]*fakeProvider{src.Name: provider})
	svc.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	var firstID string
	for _, version := range []string{"1.0", "2.0"} {
		data := syntheticZIP(t, map[string][]byte{"manifest.json": []byte(
			fmt.Sprintf(`{"manifest_version":3,"name":"Tool","version":%q}`, version)),
		})
		target := descriptor(src, version, data)
		target.Name = "Tool-v" + version + ".xpi"
		provider.artifacts, provider.contents[version] = []providers.Artifact{target}, data
		got, err := svc.Once(t.Context(), []config.Source{src})
		if err != nil || got.Published != 1 || got.Failures != 0 {
			t.Fatalf("automatic publication: %+v, %v", got, err)
		}
		entries := catalogue(t, svc.RuntimeDir)
		if len(entries) != 1 {
			t.Fatalf("expected a single extension, got %v", entries)
		}
		for id, entry := range entries {
			if firstID == "" {
				firstID = id
			}
			if entry.GeckoID != nil || id != firstID || entry.Version != version {
				t.Fatalf("catalogue lost its identity or version: %+v", entry)
			}
			published, err := os.ReadFile(filepath.Join(svc.RuntimeDir, "public", strings.TrimPrefix(entry.Download.URL, "/")))
			if err != nil || !bytes.Equal(published, data) {
				t.Fatal("published archive differs from the original")
			}
		}
	}
	got, err := svc.Once(t.Context(), []config.Source{src})
	if err != nil || got.Skipped != 1 || provider.downloads.Load() != 2 {
		t.Fatalf("runtime cache did not skip the existing package: %+v, %v", got, err)
	}
	if !strings.Contains(logs.String(), "No Gecko ID declared") || strings.Contains(logs.String(), "test-fixture-secret") {
		t.Fatal("compatibility log missing or exposed credentials")
	}
}

func catalogue(t *testing.T, dir string) map[string]catalogueItem {
	t.Helper()
	var cat struct {
		Version    int `json:"schema_version"`
		Extensions []catalogueItem
	}
	raw, err := os.ReadFile(filepath.Join(dir, "public/catalogue.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cat); err != nil || cat.Version != 1 || cat.Extensions == nil {
		t.Fatalf("invalid catalogue: %v", err)
	}
	result := make(map[string]catalogueItem)
	for _, item := range cat.Extensions {
		result[item.ID] = item
	}
	return result
}

func stagingEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(os.TempDir())
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary files remain: %d, %v", len(entries), err)
	}
}

func TestEndToEndAcrossSourcesAndRestart(t *testing.T) {
	a, b := source("First"), source("Second")
	first, second, third := xpiBytes(t, "@one", "1.2.3.4"), xpiBytes(t, "@two", "2"), xpiBytes(t, "@three", "3")
	wrapper := syntheticZIP(t, map[string][]byte{"a.zip": first, "nested/b.xpi": second})
	const opaqueID = "https://storage.invalid/a?token=test-fixture-secret"
	pa := &fakeProvider{artifacts: []providers.Artifact{descriptor(a, opaqueID, wrapper), descriptor(a, "third", third)},
		contents: map[string][]byte{opaqueID: wrapper, "third": third}}
	fourth := xpiBytes(t, "@four", "4")
	pb := &fakeProvider{artifacts: []providers.Artifact{descriptor(b, "single", fourth)}, contents: map[string][]byte{"single": fourth}}
	svc := setup(t, map[string]*fakeProvider{a.Name: pa, b.Name: pb})
	off := source("Off")
	off.Enabled = false
	sources := []config.Source{a, off, b}

	got, err := svc.Once(t.Context(), sources)
	if want := (Summary{Sources: 2, Discovered: 3, Downloaded: 3, Published: 4}); got != want || err != nil {
		t.Fatalf("initial summary = %+v, %v, want %+v", got, err, want)
	}
	cat := catalogue(t, svc.RuntimeDir)
	item := cat["@one"]
	if len(cat) != 4 || item.Version != "1.2.3.4" || item.Download.SHA256 != fmt.Sprintf("%x", sha256.Sum256(first)) {
		t.Fatalf("missing validated manifest metadata: %+v", cat)
	}
	payload, err := os.ReadFile(filepath.Join(svc.RuntimeDir, "public", strings.TrimPrefix(item.Download.URL, "/")))
	if err != nil || !bytes.Equal(payload, first) {
		t.Fatal("published package bytes changed")
	}
	if _, err := os.Stat(filepath.Join(svc.RuntimeDir, "private")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected persistent private files")
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svc.RuntimeDir, "public/catalogue.json"), []byte("broken"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = svc.Once(t.Context(), sources)
	if err != nil || got.Downloaded != 3 || len(catalogue(t, svc.RuntimeDir)) != 4 {
		t.Fatalf("restart failed: %+v, %v", got, err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	got, err = svc.Once(t.Context(), []config.Source{b})
	if err != nil || got.Downloaded != 1 || len(catalogue(t, svc.RuntimeDir)) != 1 {
		t.Fatal("removed source survived restart")
	}
	if _, err := os.Stat(filepath.Join(svc.RuntimeDir, "public", item.Download.URL)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale XPI survived restart")
	}
	stagingEmpty(t)
}

func TestReconfiguredSourceAndChangedArtifactMetadata(t *testing.T) {
	a := source("Tools")
	first := xpiBytes(t, "@tool", "1.9")
	p := &fakeProvider{artifacts: []providers.Artifact{descriptor(a, "same-id", first)}, contents: map[string][]byte{"same-id": first}}
	svc := setup(t, map[string]*fakeProvider{a.Name: p})
	if got, err := svc.Once(t.Context(), []config.Source{a}); err != nil || got.Published != 1 {
		t.Fatalf("initial sync: %+v, %v", got, err)
	}
	a.URL = "https://github.com/different/repository"
	if got, err := svc.Once(t.Context(), []config.Source{a}); err != nil || got.Downloaded != 1 || got.Unchanged != 1 {
		t.Fatalf("reconfigured sync: %+v, %v", got, err)
	}
	a.Token = "rotated-credential"
	if got, err := svc.Once(t.Context(), []config.Source{a}); err != nil || got.Skipped != 1 {
		t.Fatalf("rotation should preserve history: %+v, %v", got, err)
	}

	next := xpiBytes(t, "@tool", "1.10")
	p.artifacts[0], p.contents["same-id"] = descriptor(a, "same-id", next), next
	if got, err := svc.Once(t.Context(), []config.Source{a}); err != nil || got.Published != 1 ||
		catalogue(t, svc.RuntimeDir)["@tool"].Version != "1.10" {
		t.Fatalf("changed artifact did not publish a newer manifest version: %+v, %v", got, err)
	}
	p.artifacts[0], p.contents["same-id"] = descriptor(a, "same-id", first), first
	if got, err := svc.Once(t.Context(), []config.Source{a}); err != nil || got.Unchanged != 1 ||
		len(catalogue(t, svc.RuntimeDir)) != 0 {
		t.Fatalf("returning old artifact downgraded catalogue: %+v, %v", got, err)
	}
}

func TestFailuresIsolateArtifactsAndSources(t *testing.T) {
	bad, good := source("Unavailable"), source("Good")
	raw := xpiBytes(t, "@safe", "1")
	checksum := descriptor(good, "checksum", raw)
	checksum.SHA256 = strings.Repeat("0", 64)
	badZIP := []byte("not an archive")
	p := &fakeProvider{
		artifacts: []providers.Artifact{checksum, descriptor(good, "bad-zip", badZIP), descriptor(good, "success", raw)},
		contents:  map[string][]byte{"checksum": raw, "bad-zip": badZIP, "success": raw},
	}
	svc := setup(t, map[string]*fakeProvider{bad.Name: {discover: func(context.Context) ([]providers.Artifact, error) {
		return nil, fmt.Errorf("https://upstream.invalid/test-fixture-secret: %w", providers.ErrAuthentication)
	}}, good.Name: p})
	var logs bytes.Buffer
	svc.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	got, err := svc.Once(t.Context(), []config.Source{bad, good})
	if want := (Summary{Sources: 2, Discovered: 3, Downloaded: 2, Published: 1, Failures: 3}); got != want || err == nil {
		t.Fatalf("sync = %+v, %v, want %+v and an error", got, err, want)
	}
	for _, want := range []string{"authentication or permissions", "download integrity failure", "invalid Firefox package", "ZIP structure"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing safe diagnostic %q", want)
		}
	}
	if strings.Contains(logs.String(), "test-fixture-secret") || strings.Contains(logs.String(), "https://") {
		t.Fatal("logs exposed upstream data")
	}
	p.artifacts[0] = descriptor(good, "checksum", raw)
	p.artifacts[1], p.contents["bad-zip"] = descriptor(good, "bad-zip", raw), raw
	got, err = svc.Once(t.Context(), []config.Source{good})
	if err != nil || got.Downloaded != 2 || got.Unchanged != 2 || got.Skipped != 1 {
		t.Fatalf("failed artifacts were not retried safely: %+v, %v", got, err)
	}
	stagingEmpty(t)
}

func TestPublisherConflictsDoNotMarkSuccess(t *testing.T) {
	a, b := source("Owner"), source("Other")
	raw := xpiBytes(t, "@owned", "1")
	pa := &fakeProvider{artifacts: []providers.Artifact{descriptor(a, "owned", raw)}, contents: map[string][]byte{"owned": raw}}
	pb := &fakeProvider{artifacts: []providers.Artifact{descriptor(b, "claims", raw)}, contents: map[string][]byte{"claims": raw}}
	svc := setup(t, map[string]*fakeProvider{a.Name: pa, b.Name: pb})
	var logs bytes.Buffer
	svc.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	if got, err := svc.Once(t.Context(), []config.Source{a, b}); err == nil || got.Published != 1 || got.Failures != 1 {
		t.Fatalf("expected ownership rejection: %+v, %v", got, err)
	}
	incompatible := xpiBytes(t, "@owned", "1.0")
	pa.artifacts = append(pa.artifacts, descriptor(a, "conflict", incompatible))
	pa.contents["conflict"] = incompatible
	if got, err := svc.Once(t.Context(), []config.Source{a, b}); err == nil || got.Failures != 2 ||
		got.Downloaded != 2 || got.Skipped != 1 {
		t.Fatalf("expected retry and equivalent version rejection: %+v, %v", got, err)
	}
	if !strings.Contains(logs.String(), "source ownership conflict") || !strings.Contains(logs.String(), "version conflict") {
		t.Fatal("publication conflicts were not distinguished")
	}
}

func TestOnlyCompletePassRemovesItems(t *testing.T) {
	a := source("Tools")
	data := xpiBytes(t, "@tool", "1")
	asset := descriptor(a, "one", data)
	p := &fakeProvider{artifacts: []providers.Artifact{asset}, contents: map[string][]byte{"one": data}}
	svc := setup(t, map[string]*fakeProvider{a.Name: p})
	run := func(failure bool, count int) {
		t.Helper()
		_, err := svc.Once(t.Context(), []config.Source{a})
		if (err != nil) != failure || len(catalogue(t, svc.RuntimeDir)) != count {
			t.Fatalf("unexpected catalogue or error %v", err)
		}
	}
	run(false, 1)
	p.discover = func(context.Context) ([]providers.Artifact, error) {
		return []providers.Artifact{}, providers.ErrNetwork
	}
	run(true, 1)
	p.discover = nil
	p.artifacts = []providers.Artifact{{SourceName: a.Name}}
	run(true, 1)
	p.artifacts = []providers.Artifact{descriptor(a, "bad", []byte("bad"))}
	run(true, 1)
	p.artifacts = nil
	run(false, 0)
	p.artifacts = []providers.Artifact{asset}
	run(false, 1)
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	p.discover = func(context.Context) ([]providers.Artifact, error) { return nil, providers.ErrNetwork }
	run(true, 0)
}

type cancelReader struct {
	ctx     context.Context
	started chan<- struct{}
	closed  atomic.Bool
}

func (r *cancelReader) Read([]byte) (int, error) {
	close(r.started)
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func (r *cancelReader) Close() error {
	r.closed.Store(true)
	return nil
}

func TestCancelDownloadCleansPrivateFile(t *testing.T) {
	a := source("Tools")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	var reader *cancelReader
	p := &fakeProvider{artifacts: []providers.Artifact{{ID: "test", SourceName: a.Name}},
		download: func(ctx context.Context, _ providers.Artifact) (io.ReadCloser, error) {
			reader = &cancelReader{ctx: ctx, started: started}
			return reader, nil
		}}
	svc := setup(t, map[string]*fakeProvider{a.Name: p})
	done := make(chan error, 1)
	go func() {
		_, err := svc.Once(ctx, []config.Source{a})
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !reader.closed.Load() {
		t.Fatalf("download was not cancelled and closed: %v", err)
	}
	stagingEmpty(t)
	if _, err := os.Stat(filepath.Join(svc.RuntimeDir, "private/sync-state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled artifact was marked as processed")
	}
}

func TestEmptySourceList(t *testing.T) {
	svc := setup(t, nil)
	summary, err := svc.Once(t.Context(), nil)
	if err != nil || summary != (Summary{}) || len(catalogue(t, svc.RuntimeDir)) != 0 {
		t.Fatalf("empty source list: %+v, %v", summary, err)
	}
	body, err := os.ReadFile(filepath.Join(svc.RuntimeDir, "public/config.json"))
	if err != nil || !bytes.Contains(body, []byte(config.DefaultBranding().Title)) {
		t.Fatal("startup without sources did not publish default branding")
	}
}

func TestBrandingAvailableWhenUpstreamFails(t *testing.T) {
	cfg, err := config.Parse([]string{
		"STORE_URL=https://extensions.internal:8443", "SOUKARR_TITLE=Outils 🧰",
		"SOUKARR_THEMES=paper,terminal", "SOUKARR_DEFAULT_THEME=terminal",
		"SYNC_INTERVAL=711", "SOURCES_LIST=Test", "SOURCE_test_TYPE=GITHUB",
		"SOURCE_test_MODE=RELEASE", "SOURCE_test_FILES=*.xpi",
		"SOURCE_test_TOKEN=fixture-private-token", "SOURCE_test_URL=https://private.fixture/Org/Repo",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{}
	svc := setup(t, map[string]*fakeProvider{"Test": provider})
	svc.Branding = cfg.Branding
	provider.discover = func(context.Context) ([]providers.Artifact, error) {
		body, err := os.ReadFile(filepath.Join(svc.RuntimeDir, "public/config.json"))
		if err != nil {
			t.Fatal(err)
		}
		var public map[string]any
		if err := json.Unmarshal(body, &public); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"schema_version": float64(1), "title": cfg.Branding.Title, "subtitle": cfg.Branding.Subtitle,
			"search_placeholder": cfg.Branding.SearchPlaceholder, "empty_message": cfg.Branding.EmptyMessage,
			"no_results_message": cfg.Branding.NoResultsMessage,
			"themes":             []any{"paper", "terminal"}, "default_theme": "terminal",
		}
		if !reflect.DeepEqual(public, want) {
			t.Fatal("public branding differs from its field allowlist")
		}
		return nil, providers.ErrNetwork
	}
	summary, err := svc.Once(t.Context(), cfg.Sources)
	if !errors.Is(err, errFailedSources) || summary.Failures != 1 {
		t.Fatalf("upstream failure was not observed: %+v, %v", summary, err)
	}
	if _, err := os.Stat(filepath.Join(svc.RuntimeDir, "public/config.json")); err != nil {
		t.Fatalf("branding disappeared after upstream failure: %v", err)
	}
}

func TestSourceRunHoldsPublicationLock(t *testing.T) {
	a := source("Locked")
	raw := xpiBytes(t, "@locked", "1")
	p := &fakeProvider{contents: map[string][]byte{"locked": raw}}
	svc := setup(t, map[string]*fakeProvider{a.Name: p})
	checkLocked := func() {
		t.Helper()
		file, err := os.OpenFile(filepath.Join(svc.RuntimeDir, ".writer"), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("source run did not prevent a second publisher from locking: %v", err)
		}
	}
	p.discover = func(context.Context) ([]providers.Artifact, error) {
		checkLocked()
		return []providers.Artifact{descriptor(a, "locked", raw)}, nil
	}
	p.download = func(context.Context, providers.Artifact) (io.ReadCloser, error) {
		checkLocked()
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
	if got, err := svc.Once(t.Context(), []config.Source{a}); err != nil || got.Published != 1 {
		t.Fatalf("locked synchronization failed: %+v, %v", got, err)
	}
}

func TestReconcileSharedAndRemovedWrapperMembers(t *testing.T) {
	src := source("Bundles")
	first, second := xpiBytes(t, "@first", "1"), xpiBytes(t, "@second", "2")
	bundle := syntheticZIP(t, map[string][]byte{"one.xpi": first, "two.xpi": second})
	p := &fakeProvider{artifacts: []providers.Artifact{descriptor(src, "bundle", bundle), descriptor(src, "single", first)}, contents: map[string][]byte{"bundle": bundle, "single": first}}
	svc := setup(t, map[string]*fakeProvider{src.Name: p})
	defer svc.Close()
	run := func(skipped, count int) {
		t.Helper()
		result, err := svc.Once(t.Context(), []config.Source{src})
		entries := catalogue(t, svc.RuntimeDir)
		if err != nil || result.Skipped != skipped || len(entries) != count || entries["@first"].Version != "1" {
			t.Fatalf("unexpected pass: %+v %v %v", result, err, entries)
		}
	}
	run(0, 2)
	p.artifacts = p.artifacts[1:]
	run(1, 1)
	run(1, 1)
}
