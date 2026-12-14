package xpi

import (
	"strings"
	"testing"
)

func TestManifestValidation(t *testing.T) {
	tests := []struct {
		name, raw, want string
	}{
		{"invalid manifest version", strings.Replace(mv3Manifest, "version\":3", "version\":4", 1), "manifest_version"},
		{"missing name", strings.Replace(mv3Manifest, `"name":"Firefox Tool",`, "", 1), "name"},
		{"wrong-case required key", strings.Replace(mv3Manifest, `"name"`, `"Name"`, 1), "name"},
		{"duplicate name", strings.Replace(mv3Manifest, `"name":"Firefox Tool"`, `"name":"one","name":"two"`, 1), "unambiguous"},
		{"invalid ID", strings.Replace(mv3Manifest, "tool@internal", "just-a-name", 1), "ID is invalid"},
		{"empty explicit ID", strings.Replace(mv3Manifest, "tool@internal", "", 1), "ID is invalid"},
		{"null explicit ID", strings.Replace(mv3Manifest, `"tool@internal"`, "null", 1), "ID is invalid"},
		{"conflicting IDs", strings.TrimSuffix(mv3Manifest, "}") + `,"applications":{"gecko":{"id":"other@internal"}}}`, "conflicting"},
		{"legacy MV3 only", strings.Replace(mv2Manifest, "version\":2", "version\":3", 1), "browser_specific_settings"},
		{"unsafe locale", strings.TrimSuffix(mv3Manifest, "}") + `,"default_locale":"../en"}`, "default_locale is invalid"},
		{"insecure update", strings.Replace(mv3Manifest, `"id":"tool@internal"`, `"id":"tool@internal","update_url":"http://example.invalid/update"`, 1), "update URL must be HTTPS"},
		{"embedded credentials", strings.Replace(mv3Manifest, `"id":"tool@internal"`, `"id":"tool@internal","update_url":"https://private:secret@example.invalid/update"`, 1), "without embedded credentials"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseManifest([]byte(tt.raw))
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("wanted redacted %q, got %v", tt.want, err)
			}
		})
	}
}

func TestIDOptionalInBothManifestVersions(t *testing.T) {
	for _, version := range []string{"2", "3"} {
		raw := `{"manifest_version":` + version + `,"name":"Firefox Tool","version":"1"}`
		got, err := parseManifest([]byte(raw))
		if err != nil || got.ID != "" {
			t.Fatalf("manifest v%s with no ID: %+v, %v", version, got, err)
		}
	}
}

func TestFirefoxVersions(t *testing.T) {
	for _, version := range []string{"1.01", "1.2.3-beta.1", "1.2.3.4.5", "1000000000", "1..0", "1+", "1.00", "v1", ""} {
		t.Run(version, func(t *testing.T) {
			raw := strings.Replace(mv3Manifest, "2.100000.0.4", version, 1)
			if _, err := parseManifest([]byte(raw)); err == nil {
				t.Fatalf("accepted invalid Firefox version %q", version)
			}
		})
	}
	for _, version := range []string{"0", "0.0", "1", "2.100000.0.4", "999999999"} {
		raw := strings.Replace(mv3Manifest, "2.100000.0.4", version, 1)
		if _, err := parseManifest([]byte(raw)); err != nil {
			t.Errorf("valid Firefox version %q: %v", version, err)
		}
	}
}

func TestBoundedLocalizationExpansion(t *testing.T) {
	template := strings.Repeat("__MSG_key__", 60)
	_, ok := substitute(template, localizedToken, func(string) (string, bool) {
		return strings.Repeat("x", metadataLimit), true
	})
	if ok {
		t.Fatal("metadata expansion exceeded the limit")
	}
}

func FuzzParseManifest(f *testing.F) {
	f.Add([]byte(mv2Manifest))
	f.Add([]byte(mv3Manifest))
	f.Add([]byte(`{"manifest_version":3,"manifest_version":2}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			t.Skip()
		}
		parsed, err := parseManifest(data)
		if err == nil && (parsed.ID != "" && !ValidID(parsed.ID) || !ValidVersion(parsed.Version)) {
			t.Fatalf("successful parse produced invalid identity: %q / %q", parsed.ID, parsed.Version)
		}
	})
}
