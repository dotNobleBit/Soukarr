package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

func TestSyncCommandSelectsAndSummarizesSources(t *testing.T) {
	cfg := config.Config{
		StoreURL: "https://extensions.internal:8443",
		Sources: []config.Source{
			{Name: "First", Enabled: true, Type: config.GitHub, Mode: config.Release},
			{Name: "Second", Enabled: true, Type: config.GitLab, Mode: config.Artifact},
			{Name: "Off", Enabled: false},
		},
	}
	load := func() (config.Config, error) { return cfg, nil }
	var visited []string
	create := func(source config.Source) (providers.Provider, error) {
		visited = append(visited, source.Name)
		return diagnosticProvider{discover: func(context.Context) ([]providers.Artifact, error) { return nil, nil }}, nil
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"sync", "--source", "second"}, "Second"},
		{[]string{"sync"}, "First,Second"},
	} {
		visited = nil
		var out bytes.Buffer
		err := runCommand(t.Context(), tt.args, &out, load, create)
		if err != nil || strings.Join(visited, ",") != tt.want ||
			!strings.Contains(out.String(), "Synchronization completed") ||
			!strings.Contains(out.String(), "artifacts_skipped=0") || !strings.Contains(out.String(), "failures=0") {
			t.Fatalf("sync output %q, sources %v, error %v", out.String(), visited, err)
		}
	}
	for _, tt := range []struct{ source, want string }{{"missing", "unknown source"}, {"Off", "disabled"}, {"", "--source must identify"}} {
		err := runCommand(t.Context(), []string{"sync", "--source", tt.source}, io.Discard, load, nil)
		requireDiagnosticError(t, err, tt.want)
	}
}
