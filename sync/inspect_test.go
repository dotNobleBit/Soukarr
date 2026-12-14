package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectCommandDoesNotNeedProviderConfiguration(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	manifest, err := writer.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(manifest, `{"manifest_version":3,"name":"Tool\u001b[31m\nsecond line","description":"https://private:query-secret@example.invalid/","author":"Author","version":"1.2.3.4","browser_specific_settings":{"gecko":{"id":"tool@internal","update_url":"https://extensions.internal:8443/updates/tool.json?token=query-secret#secret"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "tool.xpi")
	if err := os.WriteFile(filename, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STORE_URL", "https://extensions.internal:8443")
	t.Setenv("SOURCES_LIST", "bad source")
	var out bytes.Buffer
	err = runCommand(t.Context(), []string{"inspect", "--file", filename}, &out, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	output := out.String()
	for _, want := range []string{
		`id="tool@internal"`, `name="Tool\x1b[31m\nsecond line"`, `description=[redacted]`, `author="Author"`,
		"manifest_version=3", fmt.Sprintf("size_bytes=%d sha256=%x", archive.Len(), sha256.Sum256(archive.Bytes())),
		"icon=unavailable", "matches the STORE_URL origin and /updates/ path", "Signature and publisher authenticity were not verified",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("inspection output missing %q", want)
		}
	}
	if strings.ContainsAny(output, "\x1b\r") || strings.Contains(output, "query-secret") || strings.Contains(output, "https://") {
		t.Fatal("inspection printed a terminal control character or sensitive URL")
	}
}

func TestInspectRejectsInvalidFileAndFlags(t *testing.T) {
	for _, args := range [][]string{{"inspect"}, {"inspect", "--source", "irrelevant"}} {
		if err := runCommand(t.Context(), args, io.Discard, nil, nil); err == nil {
			t.Error("invalid inspect arguments were accepted")
		}
	}
	filename := filepath.Join(t.TempDir(), "fixture-secret.xpi")
	if err := os.WriteFile(filename, []byte("not a ZIP"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runCommand(t.Context(), []string{"inspect", "--file", filename}, io.Discard, nil, nil)
	requireDiagnosticError(t, err, "inspection failed")
}

func TestUpdateCompatibility(t *testing.T) {
	for _, tt := range []struct{ update, store, want string }{
		{"", "", "not declared"},
		{"https://store.example/updates/tool.json", "", "compatibility unknown"},
		{"https://store.example:8443/updates/tool.json", "https://store.example", "different origin"},
		{"https://store.example:443/other/tool.json", "https://STORE.example", "outside its /updates/ path"},
		{"https://store.example:8443/base/updates/tool.json", "https://store.example:8443/base", "origin and /updates/ path"},
	} {
		if result := updateCompatibility(tt.update, tt.store); !strings.Contains(result, tt.want) {
			t.Errorf("updateCompatibility = %q, want %q", result, tt.want)
		}
	}
}
