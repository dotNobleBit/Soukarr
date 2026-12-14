package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

type diagnosticProvider struct {
	discover func(context.Context) ([]providers.Artifact, error)
	download func(context.Context, providers.Artifact) (io.ReadCloser, error)
}

func (p diagnosticProvider) Discover(ctx context.Context) ([]providers.Artifact, error) {
	return p.discover(ctx)
}

func (p diagnosticProvider) Download(ctx context.Context, artifact providers.Artifact) (io.ReadCloser, error) {
	return p.download(ctx, artifact)
}

func TestParseCommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want command
		fail string
	}{
		{name: "check", args: []string{"check"}, want: command{name: "check"}},
		{name: "discover", args: []string{"discover", "--source=a"}, want: command{name: "discover", source: "a"}},
		{name: "download", args: []string{"download", "--output", "file.zip", "--artifact", "v1/ID", "--source", "a"},
			want: command{name: "download", source: "a", artifact: "v1/ID", output: "file.zip"}},
		{name: "unknown", args: []string{"fixture-secret"}, fail: "unknown command"},
		{name: "unknown flag", args: []string{"check", "--fixture-secret"}, fail: "invalid command arguments"},
		{name: "unexpected position", args: []string{"check", "fixture-secret"}, fail: "unexpected positional"},
		{name: "missing source", args: []string{"discover"}, fail: "--source"},
		{name: "missing source value", args: []string{"discover", "--source"}, fail: "invalid command arguments"},
		{name: "missing artifact", args: []string{"download", "--source=a", "--output=file.zip"}, fail: "--artifact"},
		{name: "missing output", args: []string{"download", "--source=a", "--artifact=id"}, fail: "--output"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCommand(tt.args)
			if tt.fail != "" {
				requireDiagnosticError(t, err, tt.fail)
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("parseCommand = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
	if _, err := parseCommand([]string{"download", "--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("download --help = %v, want flag.ErrHelp", err)
	}
}

func TestCheckDoesNotConstructProvider(t *testing.T) {
	var out bytes.Buffer
	err := runCommand(t.Context(), []string{"check"}, &out, func() (config.Config, error) {
		return config.Parse([]string{
			"STORE_URL=https://fixture-secret-store.example",
			"SOURCES_LIST=Alpha,Off",
			"SOURCE_alpha_TYPE=GITHUB",
			"SOURCE_alpha_MODE=RELEASE",
			"SOURCE_alpha_URL=https://fixture-secret-repo.example/Org/Repo",
			"SOURCE_alpha_TOKEN=fixture-secret-token",
			"SOURCE_alpha_FILES=*.zip",
			"SOURCE_off_ENABLED=false",
		})
	}, func(config.Source) (providers.Provider, error) {
		t.Fatal("check must not instantiate a provider")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"enabled_sources=1", "name=Alpha", "type=GITHUB", "mode=RELEASE", "sync_interval=1h0m0s"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("check output missing %q", want)
		}
	}
	if strings.Contains(out.String(), "fixture-secret") || strings.Contains(out.String(), "name=Off") {
		t.Error("check reported secrets or disabled source details")
	}
	err = runCommand(t.Context(), []string{"check"}, io.Discard, func() (config.Config, error) {
		return config.Parse([]string{"STORE_URL=https://fixture-secret@repo.example"})
	}, nil)
	requireDiagnosticError(t, err, "STORE_URL")
}

func TestDiscoverSelectsEnabledSource(t *testing.T) {
	size := int64(12)
	checksum := strings.Repeat("AB", 32)
	provider := diagnosticProvider{discover: func(context.Context) ([]providers.Artifact, error) {
		return []providers.Artifact{
			{ID: "id\x1b[31m", Name: "zip\n\t\u202ename", Version: "v1\r", Size: &size, SHA256: checksum,
				CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
			{ID: "artifact-2", Name: "https://storage.example/signed?fixture-secret", Version: "ref-fixture-secret-token"},
		}, nil
	}}
	var out bytes.Buffer
	err := runCommand(t.Context(), []string{"discover", "--source", "aLpHa"}, &out, diagnosticConfig, func(source config.Source) (providers.Provider, error) {
		if source.Name != "Alpha" {
			t.Fatalf("selected source %q", source.Name)
		}
		return provider, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="id\x1b[31m"`, `name="zip\n\t\u202ename"`, `upstream_version="v1\r"`,
		"size_bytes=12", "sha256=" + strings.ToLower(checksum), "created_at=2026-01-02T03:04:05Z",
		"name=[redacted] upstream_version=[redacted] size_bytes=unavailable sha256=unavailable created_at=unavailable", "Discovered 2 artifacts."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("discover output missing %q", want)
		}
	}
	if strings.ContainsAny(out.String(), "\x1b\t\r\u202e") || strings.Count(out.String(), "\n") != 3 ||
		strings.Contains(out.String(), "fixture-secret") || strings.Contains(out.String(), "storage.example") {
		t.Error("discovery output exposed terminal controls or sensitive text")
	}
	for _, tt := range []struct{ name, want string }{{"Unknown", "unknown source"}, {"off", "disabled"}} {
		err := runCommand(t.Context(), []string{"discover", "--source", tt.name}, io.Discard, diagnosticConfig, nil)
		requireDiagnosticError(t, err, tt.want)
	}
}

func TestCommandRedactsProviderErrors(t *testing.T) {
	raw := errors.New("Authorization: fixture-secret-token, response from https://example.org/signed?fixture-secret")
	err := runCommand(t.Context(), []string{"discover", "--source=alpha"}, io.Discard, diagnosticConfig,
		func(config.Source) (providers.Provider, error) { return nil, raw })
	requireDiagnosticError(t, err, "could not create a provider")

	provider := diagnosticProvider{discover: func(context.Context) ([]providers.Artifact, error) { return nil, raw }}
	err = runCommand(t.Context(), []string{"discover", "--source=alpha"}, io.Discard, diagnosticConfig, diagnosticFactory(provider))
	requireDiagnosticError(t, err, "artifact discovery failed")
}

func TestDownloadCommandSelectsExactOpaqueID(t *testing.T) {
	const data = "streamed artifact"
	for _, withChecksum := range []bool{false, true} {
		t.Run(fmt.Sprintf("checksum=%t", withChecksum), func(t *testing.T) {
			reader := &trackedDiagnosticReader{Reader: strings.NewReader(data)}
			artifact := providers.Artifact{ID: "../branch/Id", Size: new(int64(len(data)))}
			checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
			if withChecksum {
				artifact.SHA256 = strings.ToUpper(checksum)
			}
			provider := diagnosticProvider{
				discover: func(context.Context) ([]providers.Artifact, error) {
					return []providers.Artifact{{ID: "../branch/id"}, artifact}, nil
				},
				download: func(_ context.Context, got providers.Artifact) (io.ReadCloser, error) {
					if got.ID != artifact.ID {
						t.Fatalf("selected artifact %q, want %q", got.ID, artifact.ID)
					}
					return reader, nil
				},
			}
			dir := t.TempDir()
			output := filepath.Join(dir, "extension.zip")
			var out bytes.Buffer
			err := runCommand(t.Context(), []string{"download", "--source", "ALPHA", "--artifact", artifact.ID, "--output", output},
				&out, diagnosticConfig, diagnosticFactory(provider))
			if err != nil {
				t.Fatal(err)
			}
			dataOnDisk, err := os.ReadFile(output)
			if err != nil || string(dataOnDisk) != data || !reader.closed {
				t.Fatalf("saved file or closed stream incorrect: %q, %v, %t", dataOnDisk, err, reader.closed)
			}
			info, err := os.Stat(output)
			if err != nil || info.Mode().Perm()&0o077 != 0 {
				t.Fatalf("download did not have private permissions: %v", err)
			}
			status := "upstream checksum unavailable"
			if withChecksum {
				status = "upstream checksum verified"
			}
			want := fmt.Sprintf("Downloaded %d bytes. SHA-256 %s (%s).", len(data), checksum, status)
			if !strings.Contains(out.String(), want) {
				t.Errorf("unexpected download summary: %q", out.String())
			}
			assertDiagnosticDirectory(t, dir, "extension.zip")
		})
	}
}

func TestDownloadRejectsUndiscoveredID(t *testing.T) {
	provider := diagnosticProvider{discover: func(context.Context) ([]providers.Artifact, error) {
		return []providers.Artifact{{ID: "ID"}}, nil
	}}
	dir := t.TempDir()
	err := runCommand(t.Context(), []string{"download", "--source=alpha", "--artifact=id", "--output=" + filepath.Join(dir, "new")},
		io.Discard, diagnosticConfig, diagnosticFactory(provider))
	requireDiagnosticError(t, err, "not found")
	assertDiagnosticDirectory(t, dir)
}

func diagnosticConfig() (config.Config, error) {
	return config.Config{Sources: []config.Source{
		{Name: "Alpha", Type: config.GitHub, Enabled: true, Token: "fixture-secret-token"},
		{Name: "Off", Enabled: false},
	}}, nil
}

func diagnosticFactory(provider providers.Provider) providers.Constructor {
	return func(config.Source) (providers.Provider, error) { return provider, nil }
}

func requireDiagnosticError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q", want)
	}
	if strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), "https://") {
		t.Fatal("error exposed sensitive input")
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}
