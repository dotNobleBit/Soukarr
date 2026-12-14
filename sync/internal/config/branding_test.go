package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBrandingDefaults(t *testing.T) {
	for _, entries := range [][]string{
		{store},
		{store, "SOUKARR_TITLE=", "SOUKARR_SUBTITLE= \t ", "SOUKARR_SEARCH_PLACEHOLDER=",
			"SOUKARR_EMPTY_MESSAGE=\u2003", "SOUKARR_NO_RESULTS_MESSAGE="},
	} {
		got, err := Parse(entries)
		if err != nil || !reflect.DeepEqual(got.Branding, DefaultBranding()) {
			t.Fatalf("expected branding defaults, got %+v, %v", got.Branding, err)
		}
	}
}

func TestBrandingPreservesPublicText(t *testing.T) {
	got, err := Parse([]string{
		store,
		"sOuKaRr_tItLe=  Été  工具  🧰  ",
		"SOUKARR_SUBTITLE=Version = Bêta\nDeuxième ligne",
		"SOUKARR_SEARCH_PLACEHOLDER=Chercher un Outil",
		"SOUKARR_EMPTY_MESSAGE=<em>Catalogue vide</em>",
		"SOUKARR_NO_RESULTS_MESSAGE=Aucun Résultat",
	})
	want := Branding{
		Title: "  Été  工具  🧰  ", Subtitle: "Version = Bêta\nDeuxième ligne",
		SearchPlaceholder: "Chercher un Outil", EmptyMessage: "<em>Catalogue vide</em>",
		NoResultsMessage: "Aucun Résultat",
	}
	if err != nil || !reflect.DeepEqual(got.Branding, want.WithDefaults()) {
		t.Fatalf("branding changed: got %+v, %v", got.Branding, err)
	}
}

func TestMarketplaceThemePolicy(t *testing.T) {
	for _, tt := range []struct {
		name      string
		env       []string
		themes    []string
		defaultID string
	}{
		{"defaults", nil, []string{"analyst-dark", "analyst-light", "terminal", "amber", "midnight", "paper"}, "analyst-dark"},
		{"ordered and deduplicated", []string{"soukarr_themes= PaPeR, TERMINAL, paper , amber "},
			[]string{"paper", "terminal", "amber"}, "paper"},
		{"specified default", []string{"SOUKARR_THEMES=paper,amber", "soukarr_default_theme= AMBER "},
			[]string{"paper", "amber"}, "amber"},
		{"single theme", []string{"SOUKARR_THEMES=midnight"}, []string{"midnight"}, "midnight"},
		{"default across built-ins", []string{"SOUKARR_DEFAULT_THEME=ANALYST-LIGHT"},
			[]string{"analyst-dark", "analyst-light", "terminal", "amber", "midnight", "paper"}, "analyst-light"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Parse(append([]string{store}, tt.env...))
			if err != nil || !slices.Equal(cfg.Branding.Themes, tt.themes) || cfg.Branding.DefaultTheme != tt.defaultID {
				t.Fatalf("theme policy = %v with default %q, error %v", cfg.Branding.Themes, cfg.Branding.DefaultTheme, err)
			}
		})
	}
}

func TestInvalidMarketplaceThemePolicy(t *testing.T) {
	for _, tt := range []struct {
		env  []string
		want string
	}{
		{[]string{"SOUKARR_THEMES="}, "SOUKARR_THEMES: provide"},
		{[]string{"SOUKARR_THEMES=paper,,amber"}, "SOUKARR_THEMES: provide"},
		{[]string{"SOUKARR_THEMES=paper,private-fixture"}, "SOUKARR_THEMES: unknown"},
		{[]string{"SOUKARR_DEFAULT_THEME=private-fixture"}, "SOUKARR_DEFAULT_THEME: choose"},
		{[]string{"SOUKARR_THEMES=paper", "SOUKARR_DEFAULT_THEME=amber"}, "SOUKARR_DEFAULT_THEME: choose"},
		{[]string{"SOUKARR_THEMES=paper", "soukarr_themes=amber"}, "SOUKARR_THEMES: conflicting"},
	} {
		_, err := Parse(append([]string{store}, tt.env...))
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "private-fixture") {
			t.Fatalf("wanted safe error %q, got %v", tt.want, err)
		}
	}
}

func TestBrandingLimitsAndDuplicates(t *testing.T) {
	for _, tt := range []struct {
		key string
		max int
	}{
		{"SOUKARR_TITLE", 120}, {"SOUKARR_SUBTITLE", 320}, {"SOUKARR_SEARCH_PLACEHOLDER", 120},
		{"SOUKARR_EMPTY_MESSAGE", 320}, {"SOUKARR_NO_RESULTS_MESSAGE", 320},
	} {
		t.Run(tt.key, func(t *testing.T) {
			max := strings.Repeat("🧰", tt.max)
			if _, err := Parse([]string{store, tt.key + "=" + max}); err != nil {
				t.Fatalf("expected a limit based on Unicode characters: %v", err)
			}
			for _, value := range []string{max + "x", "fixture\xff"} {
				_, err := Parse([]string{store, tt.key + "=" + value})
				if err == nil || !strings.Contains(err.Error(), tt.key) || strings.Contains(err.Error(), value) {
					t.Fatalf("expected a redacted validation error for %s, got %v", tt.key, err)
				}
			}
		})
	}
	_, err := Parse([]string{store, "soukarr_title=one", "SOUKARR_TITLE=two"})
	if err == nil || !strings.Contains(err.Error(), "SOUKARR_TITLE: conflicting") {
		t.Fatalf("expected a conflicting brand key error, got %v", err)
	}
}
