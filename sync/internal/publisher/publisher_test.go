package publisher

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

const uuid = "{c7f32e91-8b46-4da5-a219-6ef083b54c72}"

func zipBytes(t testing.TB, entries ...mapEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, entry := range entries {
		w, err := writer.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

type mapEntry struct {
	name string
	data []byte
}

func extensionBytes(t testing.TB, id, version, name, description, update string, icon bool) []byte {
	t.Helper()
	gecko := make(map[string]string)
	if id != "" {
		gecko["id"] = id
	}
	if update != "" {
		gecko["update_url"] = update
	}
	fields := map[string]any{
		"manifest_version": 3, "name": name, "description": description, "version": version,
		"browser_specific_settings": map[string]any{"gecko": gecko},
	}
	var resources []mapEntry
	if icon {
		var raster bytes.Buffer
		if err := png.Encode(&raster, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
			t.Fatal(err)
		}
		fields["icons"] = map[string]string{"32": "icon.png"}
		resources = append(resources, mapEntry{"icon.png", raster.Bytes()})
	}
	manifest, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return zipBytes(t, append([]mapEntry{{"manifest.json", manifest}}, resources...)...)
}

func validated(t *testing.T, data []byte) *xpi.Artifact {
	t.Helper()
	artifact, err := xpi.Validate(t.Context(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := artifact.Close(); err != nil {
			t.Error(err)
		}
	})
	return artifact
}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

func provenance() Publication {
	return Publication{
		Source: config.Source{Name: "Test", Type: config.GitHub, Enabled: true,
			URL: "https://private.example/owner/repo", Token: "fixture-private-token"},
	}
}

func read(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readCatalogue(t *testing.T, dir string) catalogue {
	t.Helper()
	var got catalogue
	if err := json.Unmarshal(read(t, dir, cataloguePath), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (s *Store) Publish(ctx context.Context, artifact *xpi.Artifact, pub Publication) ([]Result, error) {
	batch := s.Begin()
	results, err := batch.Prepare(ctx, artifact, pub)
	if err != nil {
		return nil, err
	}
	return results, batch.Commit(ctx, pub.Source.Name, results, false)
}

func TestEmptyStoreAndPublishedWrapper(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	empty := readCatalogue(t, dir)
	if empty.SchemaVersion != 1 || empty.Extensions == nil || len(empty.Extensions) != 0 || empty.GeneratedAt.IsZero() ||
		len(s.active) != 0 {
		t.Fatalf("invalid empty store: %+v", empty)
	}
	a := extensionBytes(t, uuid, "0.0.1", "Example Extension",
		"Description https://private.example/owner/repo?sig=secret fixture-private-token", "", true)
	b := extensionBytes(t, "@other", "1.2.3.4", "Another", "", "https://publisher.example/live?token=secret", false)
	wrapper := validated(t, zipBytes(t, mapEntry{"a.xpi", a}, mapEntry{"b.zip", b}))
	results, err := s.Publish(t.Context(), wrapper, provenance())
	if err != nil || len(results) != 2 || results[0].Unchanged || results[0].ID != uuid {
		t.Fatalf("publication = %+v, %v", results, err)
	}
	cat := readCatalogue(t, dir)
	if len(cat.Extensions) != 2 || cat.Extensions[0].ID != "@other" || cat.Extensions[1].ID != uuid {
		t.Fatalf("unexpected catalogue: %+v", cat)
	}
	if item := cat.Extensions[0]; item.Description != nil || item.Author != nil || item.Icon != nil {
		t.Fatalf("optional catalogue fields must be null: %+v", item)
	}
	item := cat.Extensions[1]
	sum := fmt.Sprintf("%x", sha256.Sum256(a))
	if item.Version != "0.0.1" || item.Name != "Example Extension" || item.Download.SHA256 != sum ||
		item.Download.URL != "/extensions/"+sum+".xpi" || item.Download.Size != int64(len(a)) ||
		item.Icon == nil || !strings.HasPrefix(*item.Icon, "/assets/icons/") || item.PublishedAt.IsZero() {
		t.Fatalf("unexpected marketplace schema values: %+v", item)
	}
	if !bytes.Equal(read(t, dir, publicPath(strings.TrimPrefix(item.Download.URL, "/"))), a) {
		t.Fatal("original XPI bytes changed")
	}
	if _, err := png.Decode(bytes.NewReader(read(t, dir, publicPath(strings.TrimPrefix(*item.Icon, "/"))))); err != nil {
		t.Fatalf("invalid PNG icon: %v", err)
	}
	got := string(read(t, dir, cataloguePath))
	for _, forbidden := range []string{"fixture-private-token", "private.example", "publisher.example", "sig=secret", "token=secret"} {
		if strings.Contains(got, forbidden) {
			t.Error("catalogue leaked private data")
		}
	}
	for _, name := range []string{s.active[uuid].PackagePath, s.active[uuid].IconPath} {
		info, err := os.Stat(filepath.Join(dir, publicPath(name)))
		if err != nil || info.Mode().Perm() != 0o444 {
			t.Fatalf("expected read-only published file %s: %v", name, err)
		}
	}
}

func TestVersionOwnershipAndIdempotence(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	pub := provenance()
	latest := validated(t, extensionBytes(t, uuid, "1.10", "Newest", "", "", false))
	old := validated(t, extensionBytes(t, uuid, "1.9.999999999", "Older", "", "", false))
	for _, artifact := range []*xpi.Artifact{latest, old} {
		if _, err := s.Publish(t.Context(), artifact, pub); err != nil {
			t.Fatal(err)
		}
	}
	before := read(t, dir, cataloguePath)
	if len(s.active) != 1 || readCatalogue(t, dir).Extensions[0].Version != "1.10" {
		t.Fatal("older import downgraded the catalogue")
	}
	pub.Source.Name = "tEST"
	results, err := s.Publish(t.Context(), latest, pub)
	if err != nil || len(results) != 1 || !results[0].Unchanged || !bytes.Equal(before, read(t, dir, cataloguePath)) {
		t.Fatalf("identical import is not idempotent: %+v, %v", results, err)
	}
	conflict := validated(t, extensionBytes(t, uuid, "1.10.0", "Conflicting bytes", "", "", false))
	if _, err := s.Publish(t.Context(), conflict, pub); err == nil || !strings.Contains(err.Error(), "different contents") {
		t.Fatalf("equivalent version was not rejected: %v", err)
	}
	pub.Source.Name = "Other"
	if _, err := s.Publish(t.Context(), latest, pub); err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("cross-source claim was not rejected: %v", err)
	}
	if !bytes.Equal(before, read(t, dir, cataloguePath)) {
		t.Fatal("a failed publication changed the valid catalogue")
	}
}

func TestWrongDigestCancellationAndUnsafeArchive(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := read(t, dir, cataloguePath)
	digest := strings.Repeat("0", 64)
	if err := s.publishBlob(t.Context(), strings.NewReader("xyz"), publicPath(packagePath(digest)), 3, digest); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("invalid stream digest was accepted: %v", err)
	}
	if _, err := xpi.Validate(t.Context(), bytes.NewReader(extensionBytes(t, "../@unsafe", "1", "Unsafe", "", "", false))); err == nil {
		t.Fatal("unsafe Gecko ID was accepted")
	}
	pkg := validated(t, extensionBytes(t, uuid, "1", "Candidate", "", "", false))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Publish(ctx, pkg, provenance()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled publication = %v", err)
	}
	for _, directory := range []string{stagingDir, "public/extensions"} {
		entries, err := os.ReadDir(filepath.Join(dir, directory))
		if err != nil || len(entries) != 0 {
			t.Fatalf("failed operation left files in %s", directory)
		}
	}
	if !bytes.Equal(old, read(t, dir, cataloguePath)) {
		t.Fatal("failed publication changed the catalogue")
	}
}

func TestStoreLockSerializesWriters(t *testing.T) {
	dir := t.TempDir()
	first := open(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	if store, err := Open(ctx, dir); store != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second writer did not wait for lock: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	open(t, dir)
}

func TestCataloguePathIsAtomicallyReplaced(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	old, err := os.Open(filepath.Join(dir, cataloguePath))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	artifact := validated(t, extensionBytes(t, uuid, "1", "New", "", "", false))
	if _, err := store.Publish(t.Context(), artifact, provenance()); err != nil {
		t.Fatal(err)
	}
	prior, err := io.ReadAll(old)
	if err != nil || !bytes.Contains(prior, []byte(`"extensions": []`)) || len(readCatalogue(t, dir).Extensions) != 1 {
		t.Fatal("catalogue replacement overwrote a reader's original file")
	}
}

func TestInterruptedCatalogueCommit(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, cataloguePath)
	if err := os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	artifact := validated(t, extensionBytes(t, "@recovery", "1", "Recovery", "", "", false))
	_, err := store.Publish(t.Context(), artifact, provenance())
	if err == nil || len(store.active) != 0 || len(store.index.latest) != 0 {
		t.Fatal("failed rename committed inventory")
	}
	if err := os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish(t.Context(), artifact, provenance()); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupAfterReplacement(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	pub := provenance()
	first := extensionBytes(t, uuid, "1", "Old", "", "", true)
	if _, err := store.Publish(t.Context(), validated(t, first), pub); err != nil {
		t.Fatal(err)
	}
	old := store.active[uuid]
	reader, err := os.Open(filepath.Join(dir, publicPath(old.PackagePath)))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	other := filepath.Join(dir, "public/extensions/unrelated.xpi")
	if err := os.WriteFile(other, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish(t.Context(), validated(t, extensionBytes(t, uuid, "2", "New", "", "", false)), pub); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.Cleanup(now); err != nil {
		t.Fatal(err)
	}
	read(t, dir, publicPath(old.PackagePath))
	if err := store.Cleanup(now.Add(gracePeriod)); err != nil {
		t.Fatal(err)
	}
	for _, blob := range []string{old.PackagePath, old.IconPath} {
		if _, err := os.Stat(filepath.Join(dir, publicPath(blob))); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("obsolete file survived cleanup")
		}
	}
	if data, err := io.ReadAll(reader); err != nil || !bytes.Equal(data, first) {
		t.Fatal("open download changed")
	}
	read(t, dir, publicPath(store.active[uuid].PackagePath))
	read(t, dir, "public/extensions/unrelated.xpi")
}

func TestStartupClearsOnlyGeneratedFiles(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	raw := extensionBytes(t, uuid, "4", "Original", "", "", true)
	if _, err := s.Publish(t.Context(), validated(t, raw), provenance()); err != nil {
		t.Fatal(err)
	}
	prior := s.active[uuid]
	interrupted, err := s.stage(strings.NewReader("partial"), 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(dir, "public/extensions/notes.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened := open(t, dir)
	for _, name := range []string{publicPath(prior.PackagePath), publicPath(prior.IconPath), interrupted} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("startup retained %s", name)
		}
	}
	if len(readCatalogue(t, dir).Extensions) != 0 || string(read(t, dir, "public/extensions/notes.txt")) != "keep" {
		t.Fatal("unsafe reset")
	}
	pub := provenance()
	pub.Source.Name = "New"
	older := validated(t, extensionBytes(t, uuid, "1", "Rebuilt", "", "", false))
	if _, err := reopened.Publish(t.Context(), older, pub); err != nil {
		t.Fatal(err)
	}
	if readCatalogue(t, dir).Extensions[0].Version != "1" {
		t.Fatal("startup depended on historical ownership or version")
	}
}
