package config

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Branding contains public marketplace settings. Every field is served to visitors.
type Branding struct {
	Title             string   `json:"title"`
	Subtitle          string   `json:"subtitle"`
	SearchPlaceholder string   `json:"search_placeholder"`
	EmptyMessage      string   `json:"empty_message"`
	NoResultsMessage  string   `json:"no_results_message"`
	Themes            []string `json:"themes"`
	DefaultTheme      string   `json:"default_theme"`
}

var builtInThemes = []string{"analyst-dark", "analyst-light", "terminal", "amber", "midnight", "paper"}

func DefaultBranding() Branding {
	return (Branding{}).WithDefaults()
}

// WithDefaults fills omitted public settings.
func (b Branding) WithDefaults() Branding {
	b.Title = cmp.Or(b.Title, "Browser extensions")
	b.Subtitle = cmp.Or(b.Subtitle, "Browse and install extensions for Firefox-compatible browsers.")
	b.SearchPlaceholder = cmp.Or(b.SearchPlaceholder, "Search extensions")
	b.EmptyMessage = cmp.Or(b.EmptyMessage, "No extensions available yet.")
	b.NoResultsMessage = cmp.Or(b.NoResultsMessage, "No matching extensions found.")
	if len(b.Themes) == 0 {
		b.Themes = slices.Clone(builtInThemes)
	}
	b.DefaultTheme = cmp.Or(b.DefaultTheme, b.Themes[0])
	return b
}

func parseBranding(global map[string]string) (Branding, error) {
	var branding Branding
	for _, field := range []struct {
		key string
		dst *string
		max int
	}{
		{"SOUKARR_TITLE", &branding.Title, 120},
		{"SOUKARR_SUBTITLE", &branding.Subtitle, 320},
		{"SOUKARR_SEARCH_PLACEHOLDER", &branding.SearchPlaceholder, 120},
		{"SOUKARR_EMPTY_MESSAGE", &branding.EmptyMessage, 320},
		{"SOUKARR_NO_RESULTS_MESSAGE", &branding.NoResultsMessage, 320},
	} {
		value := global[field.key]
		if !utf8.ValidString(value) || utf8.RuneCountInString(value) > field.max {
			return Branding{}, fmt.Errorf("%s: expected valid UTF-8 text of at most %d characters", field.key, field.max)
		}
		if strings.TrimSpace(value) != "" {
			*field.dst = value
		}
	}
	if raw, configured := global["SOUKARR_THEMES"]; configured {
		themes, err := parseList(strings.ToLower(raw))
		if err != nil || len(themes) == 0 {
			return Branding{}, fmt.Errorf("SOUKARR_THEMES: provide a comma-separated list with at least one built-in theme")
		}
		for _, theme := range themes {
			if !slices.Contains(builtInThemes, theme) {
				return Branding{}, fmt.Errorf("SOUKARR_THEMES: unknown theme. Choose from %s", strings.Join(builtInThemes, ", "))
			}
			if !slices.Contains(branding.Themes, theme) {
				branding.Themes = append(branding.Themes, theme)
			}
		}
	}
	branding.DefaultTheme = strings.ToLower(strings.TrimSpace(global["SOUKARR_DEFAULT_THEME"]))
	branding = branding.WithDefaults()
	if !slices.Contains(branding.Themes, branding.DefaultTheme) {
		return Branding{}, fmt.Errorf("SOUKARR_DEFAULT_THEME: choose an enabled theme from %s", strings.Join(branding.Themes, ", "))
	}
	return branding, nil
}
