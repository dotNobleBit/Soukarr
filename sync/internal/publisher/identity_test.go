package publisher

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

func publishIdentity(t *testing.T, store *Store, pub Publication, archive []byte) string {
	t.Helper()
	result, err := store.Publish(t.Context(), validated(t, archive), pub)
	if err != nil || len(result) != 1 {
		t.Fatalf("publish = %+v, %v", result, err)
	}
	return result[0].ID
}

func TestFallbackIdentityUsesVersionedAssetAndSource(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	pub := provenance()
	old := extensionBytes(t, "", "1.2", "Firefox Tool", "", "", false)
	newest := extensionBytes(t, "", "2.0", "Firefox Tool", "", "", false)
	pub.ArtifactName = "Firefox-Tool-v1.2.0-firefox.xpi"
	id := publishIdentity(t, store, pub, old)
	pub.ArtifactName = "Firefox-Tool-v2.0-firefox.xpi"
	if got := publishIdentity(t, store, pub, newest); got != id || !internalID(id) {
		t.Fatalf("identity changed across versions: %q != %q", got, id)
	}
	item := readCatalogue(t, dir).Extensions[0]
	if item.GeckoID != nil || item.ID != id || item.Version != "2.0" ||
		!bytes.Equal(read(t, dir, publicPath(strings.TrimPrefix(item.Download.URL, "/"))), newest) {
		t.Fatalf("catalogue or original download changed: %+v", item)
	}
	if got := publishIdentity(t, store, pub, newest); got != id {
		t.Fatal("republication changed identity")
	}
	pub.ArtifactName = "Firefox-Tool-v3.0-firefox.xpi"
	unrelated := extensionBytes(t, "", "3.0", "Unrelated Extension", "", "", false)
	if _, err := store.Publish(t.Context(), validated(t, unrelated), pub); !errors.Is(err, ErrAmbiguousIdentity) {
		t.Fatalf("ambiguous path reuse accepted: %v", err)
	}
	pub.ArtifactName = "Other-2.0.xpi"
	if got := publishIdentity(t, store, pub, newest); got == id {
		t.Fatal("a second package from the source was merged")
	}
	pub.ArtifactName = "Firefox-Tool-v2.0-firefox.xpi"
	pub.Source.Name = "Second"
	if got := publishIdentity(t, store, pub, newest); got == id {
		t.Fatal("different sources share a fallback identity")
	}
	pub.Source = provenance().Source
	pub.Source.URL = "https://private.example/other/repository"
	if got := publishIdentity(t, store, pub, newest); got == id {
		t.Fatal("reconfigured repository shares a fallback identity")
	}
}

func TestIdentityMappingConflicts(t *testing.T) {
	store := open(t, t.TempDir())
	pub := provenance()
	pub.ArtifactName = "CI-Bundle"
	raw := extensionBytes(t, "", "1.0", "Firefox Tool", "", "", false)
	wrapper := zipBytes(t, mapEntry{"other/one-1.0.xpi", raw}, mapEntry{"other/two-1.0.xpi", raw})
	pub.Source.Identities = []config.IdentityMapping{
		{Pattern: "member/CI-Bundle/other/*.xpi", Key: "shared"},
		{Pattern: "member/CI-Bundle/other/one-*.xpi", Key: "one"},
	}
	if _, err := store.Publish(t.Context(), validated(t, wrapper), pub); !errors.Is(err, ErrAmbiguousIdentity) {
		t.Fatalf("overlapping selectors accepted: %v", err)
	}
	pub.Source.Identities = pub.Source.Identities[:1]
	if _, err := store.Publish(t.Context(), validated(t, wrapper), pub); !errors.Is(err, ErrAmbiguousIdentity) {
		t.Fatalf("two members mapped to one identity: %v", err)
	}
	pub.Source.Identities = nil
	results, err := store.Publish(t.Context(), validated(t, wrapper), pub)
	if err != nil || len(results) != 2 || results[0].ID == results[1].ID {
		t.Fatalf("wrapper packages must have separate identities: %+v, %v", results, err)
	}
}

func TestGeckoIDTransitionRequiresExplicitAssociation(t *testing.T) {
	const geckoID = "tool@internal"
	for _, associate := range []bool{false, true} {
		dir := t.TempDir()
		store := open(t, dir)
		pub := provenance()
		pub.ArtifactName = "tool-1.xpi"
		id := publishIdentity(t, store, pub, extensionBytes(t, "", "1", "Tool", "", "", false))
		pub.ArtifactName = "renamed-2.xpi"
		if associate {
			pub.Source.Identities = []config.IdentityMapping{{Pattern: "asset/renamed-*.xpi", Key: id}}
		}
		newID := publishIdentity(t, store, pub, extensionBytes(t, geckoID, "2", "Tool renamed", "", "", false))
		expectedID, count := geckoID, 2
		if associate {
			expectedID, count = id, 1
		}
		if newID != expectedID || len(readCatalogue(t, dir).Extensions) != count {
			t.Fatalf("unexpected transition: associate=%t id=%q", associate, newID)
		}
		pub.Source.Identities = nil
		explicit := extensionBytes(t, geckoID, "3", "Tool renamed", "", "", false)
		if got := publishIdentity(t, store, pub, explicit); got != expectedID {
			t.Fatalf("runtime Gecko association changed: %q", got)
		}
		for _, item := range readCatalogue(t, dir).Extensions {
			if item.ID == expectedID && (item.GeckoID == nil || *item.GeckoID != geckoID) {
				t.Fatal("catalogue omitted the declared Gecko ID")
			}
		}
		pub.Source.Name = "Other"
		if _, err := store.Publish(t.Context(), validated(t, explicit), pub); !errors.Is(err, ErrOwnershipConflict) {
			t.Fatalf("another source took ownership of the Gecko ID: %v", err)
		}
	}
}
