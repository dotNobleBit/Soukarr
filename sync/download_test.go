package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

type trackedDiagnosticReader struct {
	io.Reader
	closed bool
}

func (r *trackedDiagnosticReader) Close() error {
	r.closed = true
	return nil
}

func TestSaveArtifactRejectsInvalidDownload(t *testing.T) {
	tests := []struct {
		name        string
		artifact    providers.Artifact
		limit       int64
		wantError   string
		expectReads bool
	}{
		{"checksum mismatch", providers.Artifact{SHA256: strings.Repeat("0", 64)}, 10, "SHA-256 does not match", true},
		{"invalid checksum", providers.Artifact{SHA256: "fixture-secret"}, 10, "SHA-256 metadata is invalid", false},
		{"size mismatch", providers.Artifact{Size: new(int64(2))}, 10, "size does not match", true},
		{"metadata size limit", providers.Artifact{Size: new(int64(5))}, 3, "size limit", false},
		{"streamed size limit", providers.Artifact{}, 2, "size limit", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			started := false
			body := &trackedDiagnosticReader{Reader: strings.NewReader("abc")}
			provider := diagnosticProvider{download: func(context.Context, providers.Artifact) (io.ReadCloser, error) {
				started = true
				return body, nil
			}}
			_, err := saveArtifact(t.Context(), provider, tt.artifact, filepath.Join(dir, "artifact"), tt.limit)
			requireDiagnosticError(t, err, tt.wantError)
			if started != tt.expectReads || body.closed != tt.expectReads {
				t.Errorf("download started=%t and closed=%t, want both %t", started, body.closed, tt.expectReads)
			}
			assertDiagnosticDirectory(t, dir)
		})
	}
}

func TestSaveArtifactDoesNotOverwrite(t *testing.T) {
	for _, kind := range []string{"existing file", "existing dangling symlink", "file created during transfer"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			destination := filepath.Join(dir, "artifact")
			createFile := func() {
				if err := os.WriteFile(destination, []byte("original"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			provider := diagnosticProvider{}
			switch kind {
			case "existing file":
				createFile()
			case "existing dangling symlink":
				if err := os.Symlink("missing", destination); err != nil {
					t.Fatal(err)
				}
			case "file created during transfer":
				provider.download = func(context.Context, providers.Artifact) (io.ReadCloser, error) {
					createFile()
					return io.NopCloser(strings.NewReader("replacement")), nil
				}
			}
			_, err := saveArtifact(t.Context(), provider, providers.Artifact{}, destination, 32)
			requireDiagnosticError(t, err, "destination already exists")
			if kind == "existing dangling symlink" {
				target, err := os.Readlink(destination)
				if err != nil || target != "missing" {
					t.Fatal("existing symlink changed")
				}
			} else {
				original, err := os.ReadFile(destination)
				if err != nil || string(original) != "original" {
					t.Fatal("existing destination changed")
				}
			}
			assertDiagnosticDirectory(t, dir, "artifact")
		})
	}
}

type diagnosticReadFunc func([]byte) (int, error)

func (f diagnosticReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestSaveArtifactCancellationAndStreamErrorCleanup(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "stream error", true: "context canceled"}[canceled], func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reads := 0
			body := &trackedDiagnosticReader{Reader: diagnosticReadFunc(func(p []byte) (int, error) {
				reads++
				if reads == 1 {
					return copy(p, "partial"), nil
				}
				if canceled {
					cancel()
				}
				return 0, errors.New("fixture-secret upstream response")
			})}
			provider := diagnosticProvider{download: func(got context.Context, _ providers.Artifact) (io.ReadCloser, error) {
				if got != ctx {
					t.Fatal("provider did not receive the command context")
				}
				return body, nil
			}}
			_, err := saveArtifact(ctx, provider, providers.Artifact{}, filepath.Join(dir, "artifact"), 10)
			requireDiagnosticError(t, err, "could not stream artifact download")
			if errors.Is(err, context.Canceled) != canceled || !body.closed {
				t.Errorf("cancellation or reader close was lost: %v, closed=%t", err, body.closed)
			}
			assertDiagnosticDirectory(t, dir)
		})
	}
}

func TestSaveArtifactRequiresDestinationDirectory(t *testing.T) {
	dir := t.TempDir()
	_, err := saveArtifact(t.Context(), diagnosticProvider{}, providers.Artifact{}, filepath.Join(dir, "missing", "file"), 10)
	requireDiagnosticError(t, err, "destination directory")
	assertDiagnosticDirectory(t, dir)
}

func assertDiagnosticDirectory(t *testing.T, dir string, expected ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(expected) {
		t.Fatalf("directory contains %d entries, expected %d", len(entries), len(expected))
	}
	for i, entry := range entries {
		if entry.Name() != expected[i] {
			t.Errorf("entry %q, want %q", entry.Name(), expected[i])
		}
	}
}
