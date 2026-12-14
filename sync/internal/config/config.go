// Package config loads and validates the synchronization service environment.
package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type SourceType string

const (
	GitHub SourceType = "GITHUB"
	GitLab SourceType = "GITLAB"
	HTTP   SourceType = "HTTP"
)

type SourceMode string

const (
	Release  SourceMode = "RELEASE"
	Artifact SourceMode = "ARTIFACT"
)

const defaultInterval = time.Hour

type Config struct {
	StoreURL     string
	SyncInterval time.Duration
	Branding     Branding
	Sources      []Source
}

type Source struct {
	Name               string
	Type               SourceType
	Mode               SourceMode
	URL                string
	APIURL             string
	Token              string
	Username           string
	Password           string
	Branch             string
	Artifacts          []string
	Files              []string
	Interval           time.Duration
	Enabled            bool
	Identities         []IdentityMapping
	DownloadButtonType string
}

// IdentityMapping maps a case-sensitive package path glob to a stable key or
// to an existing Soukarr catalogue ID in the same source.
type IdentityMapping struct {
	Pattern string
	Key     string
}

var identityMappingKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)

func parseIdentityMappings(value string) ([]IdentityMapping, error) {
	if len(value) > 16<<10 {
		return nil, errors.New("IDENTITIES: mapping list is too long")
	}
	items, err := parseList(value)
	if err != nil || len(items) > 128 {
		return nil, errors.New("IDENTITIES: expected a comma-separated list of package glob=key mappings")
	}
	var mappings []IdentityMapping
	seen := make(map[string]bool)
	for _, item := range items {
		pattern, key, ok := strings.Cut(item, "=")
		_, globErr := path.Match(pattern, "")
		if !ok || globErr != nil || seen[pattern] ||
			(!strings.HasPrefix(pattern, "asset/") && !strings.HasPrefix(pattern, "member/")) ||
			!identityMappingKey.MatchString(key) {
			return nil, errors.New("IDENTITIES: expected unique asset/ or member/ globs with lowercase identity keys")
		}
		seen[pattern] = true
		mappings = append(mappings, IdentityMapping{Pattern: pattern, Key: key})
	}
	return mappings, nil
}

func Load() (Config, error) {
	return Parse(os.Environ())
}

// Parse validates NAME=value entries without accessing the process environment.
func Parse(entries []string) (Config, error) {
	global, sourceFields, err := collectEntries(entries)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{StoreURL: global["STORE_URL"], SyncInterval: defaultInterval}
	cfg.Branding, err = parseBranding(global)
	if err != nil {
		return Config{}, err
	}
	if err := validateURL(cfg.StoreURL, true, true); err != nil {
		return Config{}, fmt.Errorf("STORE_URL: %w", err)
	}
	if value, ok := global["SYNC_INTERVAL"]; ok {
		cfg.SyncInterval, err = parseInterval(value)
		if err != nil {
			return Config{}, fmt.Errorf("SYNC_INTERVAL: %w", err)
		}
	}

	names, err := parseList(global["SOURCES_LIST"])
	if err != nil {
		return Config{}, fmt.Errorf("SOURCES_LIST: %w", err)
	}
	seen := make(map[string]bool)
	for _, name := range names {
		if !validSourceName(name) {
			return Config{}, errors.New("SOURCES_LIST: source identifiers must contain only ASCII letters and digits")
		}
		id := strings.ToUpper(name)
		if seen[id] {
			return Config{}, fmt.Errorf("SOURCES_LIST: duplicate source identifier %q", name)
		}
		seen[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(sourceFields)) {
		if !seen[id] {
			field := slices.Sorted(maps.Keys(sourceFields[id]))[0]
			return Config{}, fmt.Errorf("source %q: %s is configured but the source is absent from SOURCES_LIST", id, field)
		}
	}
	for _, name := range names {
		source, err := parseSource(name, sourceFields[strings.ToUpper(name)], cfg.SyncInterval)
		if err != nil {
			return Config{}, fmt.Errorf("source %q: %w", name, err)
		}
		cfg.Sources = append(cfg.Sources, source)
	}
	return cfg, nil
}

func collectEntries(entries []string) (map[string]string, map[string]map[string]string, error) {
	global := make(map[string]string)
	sources := make(map[string]map[string]string)
	for _, entry := range entries {
		rawKey, value, hasValue := strings.Cut(entry, "=")
		key := strings.ToUpper(rawKey)
		if globalKey(key) {
			if _, exists := global[key]; exists {
				return nil, nil, fmt.Errorf("%s: conflicting environment entries", key)
			}
			if !hasValue {
				return nil, nil, fmt.Errorf("%s: expected an environment assignment", key)
			}
			global[key] = value
			continue
		}

		suffix, isSource := strings.CutPrefix(key, "SOURCE_")
		if !isSource {
			continue
		}
		id, field, hasField := strings.Cut(suffix, "_")
		if !hasField || id == "" || field == "" || !validSourceName(strings.ReplaceAll(rawKey, "_", "")) {
			return nil, nil, errors.New("expected a source environment key in SOURCE_<name>_<field> form with an ASCII alphanumeric name")
		}
		switch field {
		case "TYPE", "MODE", "URL", "API_URL", "TOKEN", "USERNAME", "PASSWORD",
			"BRANCH", "ARTIFACTS", "FILES", "INTERVAL", "ENABLED", "IDENTITIES", "DOWNLOAD_BUTTON_TYPE":
		default:
			return nil, nil, fmt.Errorf("source %q: unknown field %s", id, field)
		}
		if !hasValue {
			return nil, nil, fmt.Errorf("source %q: %s requires an environment assignment", id, field)
		}
		if sources[id] == nil {
			sources[id] = make(map[string]string)
		}
		if _, exists := sources[id][field]; exists {
			return nil, nil, fmt.Errorf("source %q: %s has conflicting environment entries", id, field)
		}
		sources[id][field] = value
	}
	return global, sources, nil
}

func globalKey(key string) bool {
	switch key {
	case "STORE_URL", "SYNC_INTERVAL", "SOURCES_LIST",
		"SOUKARR_TITLE", "SOUKARR_SUBTITLE", "SOUKARR_SEARCH_PLACEHOLDER",
		"SOUKARR_EMPTY_MESSAGE", "SOUKARR_NO_RESULTS_MESSAGE",
		"SOUKARR_THEMES", "SOUKARR_DEFAULT_THEME":
		return true
	default:
		return false
	}
}

func parseSource(name string, fields map[string]string, interval time.Duration) (Source, error) {
	source := Source{
		Name:     name,
		Type:     SourceType(strings.ToUpper(fields["TYPE"])),
		Mode:     SourceMode(strings.ToUpper(fields["MODE"])),
		URL:      fields["URL"],
		APIURL:   fields["API_URL"],
		Token:    fields["TOKEN"],
		Username: fields["USERNAME"],
		Password: fields["PASSWORD"],
		Branch:   fields["BRANCH"],
		Interval: interval,
		Enabled:  true,
	}
	var err error
	if value, ok := fields["DOWNLOAD_BUTTON_TYPE"]; ok {
		source.DownloadButtonType = strings.ToLower(value)
		if source.DownloadButtonType != "install" && source.DownloadButtonType != "download" {
			return Source{}, errors.New("DOWNLOAD_BUTTON_TYPE: expected install or download")
		}
	}
	source.Identities, err = parseIdentityMappings(fields["IDENTITIES"])
	if err != nil {
		return Source{}, err
	}
	if value, ok := fields["ENABLED"]; ok {
		enabled, err := strconv.ParseBool(strings.ToLower(value))
		if err != nil {
			return Source{}, errors.New("ENABLED: expected a boolean")
		}
		source.Enabled = enabled
	}
	if value, ok := fields["INTERVAL"]; ok {
		parsed, err := parseInterval(value)
		if err != nil {
			return Source{}, fmt.Errorf("INTERVAL: %w", err)
		}
		source.Interval = parsed
	}
	switch source.Type {
	case GitHub, GitLab, HTTP:
	case "":
		if source.Enabled {
			return Source{}, errors.New("TYPE: required")
		}
	default:
		return Source{}, errors.New("TYPE: unsupported source type")
	}
	switch source.Mode {
	case Release, Artifact:
		if source.Type == HTTP {
			return Source{}, errors.New("MODE: HTTP sources do not use a mode")
		}
	case "":
		if source.Enabled && (source.Type == GitHub || source.Type == GitLab) {
			return Source{}, errors.New("MODE: required for repository sources")
		}
	default:
		return Source{}, errors.New("MODE: unsupported source mode")
	}

	if (source.Username == "") != (source.Password == "") {
		return Source{}, errors.New("USERNAME and PASSWORD: both are required for basic authentication")
	}
	if source.Token != "" && source.Username != "" {
		return Source{}, errors.New("TOKEN, USERNAME and PASSWORD: choose one authentication method")
	}
	authenticated := source.Token != "" || source.Username != ""
	if source.Enabled || source.URL != "" {
		if err := validateURL(source.URL, authenticated, false); err != nil {
			return Source{}, fmt.Errorf("URL: %w", err)
		}
	}
	if source.APIURL != "" {
		if err := validateURL(source.APIURL, authenticated, false); err != nil {
			return Source{}, fmt.Errorf("API_URL: %w", err)
		}
	}

	source.Artifacts, err = parseList(fields["ARTIFACTS"])
	if err != nil {
		return Source{}, fmt.Errorf("ARTIFACTS: %w", err)
	}
	source.Files, err = parseList(fields["FILES"])
	if err != nil {
		return Source{}, fmt.Errorf("FILES: %w", err)
	}
	for _, pattern := range source.Files {
		if _, err := path.Match(pattern, ""); err != nil {
			return Source{}, errors.New("FILES: invalid glob pattern")
		}
	}
	switch source.Mode {
	case Artifact:
		if source.Enabled && len(source.Artifacts) == 0 {
			return Source{}, errors.New("ARTIFACTS: required for artifact mode")
		}
		if source.Branch == "" && (source.Type == GitHub || source.Type == GitLab) {
			source.Branch = "main"
		}
	case Release:
		if source.Enabled && len(source.Files) == 0 {
			return Source{}, errors.New("FILES: required for release mode")
		}
	}
	return source, nil
}

func validSourceName(name string) bool {
	if name == "" {
		return false
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9') {
			return false
		}
	}
	return true
}

func parseList(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	items := strings.Split(value, ",")
	for i, item := range items {
		items[i] = strings.TrimSpace(item)
		if items[i] == "" {
			return nil, errors.New("empty list entry")
		}
	}
	return items, nil
}

func parseInterval(value string) (time.Duration, error) {
	seconds, err := strconv.ParseUint(value, 10, 64)
	if err != nil || seconds == 0 || seconds > uint64(math.MaxInt64/int64(time.Second)) {
		return 0, errors.New("expected a positive whole number of seconds within the duration range")
	}
	return time.Duration(seconds) * time.Second, nil
}

func validateURL(value string, requireHTTPS, isStore bool) error {
	parsed, err := url.Parse(value)
	if err != nil || !ValidURLHost(parsed) || strings.ContainsAny(value, " \t") ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("expected an absolute HTTP or HTTPS URL")
	}
	if parsed.User != nil {
		return errors.New("credentials in URLs are forbidden")
	}
	if requireHTTPS && parsed.Scheme != "https" {
		return errors.New("HTTPS is required")
	}
	if isStore && (parsed.ForceQuery || parsed.RawQuery != "" || strings.Contains(value, "#")) {
		return errors.New("query parameters and fragments are forbidden")
	}
	return nil
}

// ValidURLHost checks the host and optional port of a URL parsed by net/url.
// It leaves scheme, credentials, path, query, and fragment policy to the caller.
func ValidURLHost(parsed *url.URL) bool {
	host := parsed.Hostname()
	if host == "" {
		return false
	}
	if strings.HasPrefix(parsed.Host, "[") {
		// net/url has already validated the IPv6 literal inside the brackets.
		host = "[" + host + "]"
	} else if strings.ContainsAny(host, ":[]") {
		return false
	}

	port := parsed.Port()
	if port == "" {
		// Port returns an empty string for both an omitted port and a bare colon.
		return parsed.Host == host
	}
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number > 0 && parsed.Host == host+":"+port
}
