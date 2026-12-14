package providers

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

type testProvider struct {
	kind config.SourceType
}

func (*testProvider) Discover(context.Context) ([]Artifact, error) {
	return nil, nil
}

func (*testProvider) Download(context.Context, Artifact) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("test artifact")), nil
}

func TestFactorySelectsConstructorAndPassesSource(t *testing.T) {
	var factory Factory
	sources := []config.Source{
		{
			Name: "Release", Type: config.GitHub, Mode: config.Release,
			URL: "https://repo.example/Org/Repo", APIURL: "https://api.example/",
			Token: "test-token", Files: []string{"*-Firefox.xpi"},
			Interval: time.Minute, Enabled: true,
		},
		{
			Name: "CI", Type: config.GitLab, Mode: config.Artifact,
			URL: "https://repo.example/Team/Project", Branch: "Release/Main",
			Artifacts: []string{"Firefox", "FirefoxESR"}, Enabled: true,
		},
		{
			Name: "Web", Type: config.HTTP, URL: "https://repo.example/Catalogue",
			Username: "test-user", Password: "test-password", Enabled: true,
		},
	}
	for _, source := range sources {
		err := factory.Register(source.Type, func(got config.Source) (Provider, error) {
			if !reflect.DeepEqual(got, source) {
				t.Error("constructor received a different source configuration")
			}
			return &testProvider{kind: source.Type}, nil
		})
		if err != nil {
			t.Fatalf("Register(%s): %v", source.Type, err)
		}
	}
	for _, source := range sources {
		provider, err := factory.Create(source)
		if err != nil {
			t.Fatalf("Create(%s): %v", source.Type, err)
		}
		got, ok := provider.(*testProvider)
		if !ok || got.kind != source.Type {
			t.Errorf("Create(%s) returned the wrong provider", source.Type)
		}
	}
}

func TestFactoryRejectsInvalidRegistrations(t *testing.T) {
	var factory Factory
	first := &testProvider{kind: config.GitHub}
	constructor := func(config.Source) (Provider, error) { return first, nil }
	tests := []struct {
		name        string
		kind        config.SourceType
		constructor Constructor
		wantError   string
	}{
		{"unsupported type", "fake-secret", constructor, "unsupported provider type"},
		{"nil constructor", config.GitHub, nil, "nil constructor for provider type GITHUB"},
		{"valid registration", config.GitHub, constructor, ""},
		{"duplicate constructor", config.GitHub, func(config.Source) (Provider, error) {
			return &testProvider{kind: config.GitHub}, nil
		}, "constructor already registered for provider type GITHUB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := factory.Register(tt.kind, tt.constructor)
			if tt.wantError == "" {
				if err != nil {
					t.Fatalf("Register failed: %v", err)
				}
				return
			}
			requireSafeError(t, err, tt.wantError)
		})
	}
	provider, err := factory.Create(config.Source{Type: config.GitHub})
	if err != nil || provider != first {
		t.Fatal("duplicate registration changed the original constructor")
	}
}

func TestFactoryCreateErrorsAreSafe(t *testing.T) {
	var factory Factory
	if err := factory.Register(config.GitHub, func(source config.Source) (Provider, error) {
		return &testProvider{kind: config.GitHub}, fmt.Errorf("request to %s failed with Authorization %s, username %s and password %s",
			source.URL, source.Token, source.Username, source.Password)
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if err := factory.Register(config.HTTP, func(config.Source) (Provider, error) {
		return nil, nil
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	tests := []struct {
		name      string
		kind      config.SourceType
		wantError string
	}{
		{"unsupported type", "fake-secret", "unsupported provider type"},
		{"unregistered type", config.GitLab, "no constructor registered for provider type GITLAB"},
		{"constructor failure", config.GitHub, "failed to create provider for type GITHUB"},
		{"missing provider", config.HTTP, "constructor for provider type HTTP returned no provider"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider, err := factory.Create(config.Source{
				Type: tt.kind, Name: "fake-secret", URL: "https://repo.example/Download?sig=fake-secret",
				Token: "fake-secret-token", Username: "fake-secret-user", Password: "fake-secret-password",
			})
			if provider != nil {
				t.Error("Create returned a provider after an error")
			}
			requireSafeError(t, err, tt.wantError)
		})
	}
}

func requireSafeError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q", want)
	}
	if strings.Contains(err.Error(), "fake-secret") || strings.Contains(err.Error(), "repo.example") {
		t.Fatal("factory error exposed sensitive input")
	}
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}
