package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

func TestPublishBrandingAtomically(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.PublishBranding(t.Context(), config.Branding{}); err != nil {
		t.Fatal(err)
	}
	before := read(t, dir, brandingPath)
	var defaults publicConfig
	if err := json.Unmarshal(before, &defaults); err != nil ||
		defaults.SchemaVersion != 1 || !reflect.DeepEqual(defaults.Branding, config.DefaultBranding()) {
		t.Fatalf("published wrong defaults: %+v, %v", defaults, err)
	}
	reader, err := os.Open(filepath.Join(dir, brandingPath))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	custom := config.DefaultBranding()
	custom.Title = "<b>Outils 🧰</b>"
	custom.Themes, custom.DefaultTheme = []string{"paper", "amber"}, "amber"
	if err := store.PublishBranding(t.Context(), custom); err != nil {
		t.Fatal(err)
	}
	unchangedReader, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(unchangedReader, before) {
		t.Fatal("an already-open reader no longer sees the previous complete document")
	}
	after := read(t, dir, brandingPath)
	var got publicConfig
	if err := json.Unmarshal(after, &got); err != nil || got.SchemaVersion != 1 || !reflect.DeepEqual(got.Branding, custom) {
		t.Fatalf("new readers did not see the complete new document: %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := store.PublishBranding(ctx, config.Branding{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled branding write returned %v", err)
	}
	if !bytes.Equal(after, read(t, dir, brandingPath)) {
		t.Fatal("the cancelled publication replaced branding")
	}
}
