package xpi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

// Metadata contains plain-text marketplace fields. ID is empty when no Gecko ID
// is declared. UpdateURL omits any query
// or fragment; it is diagnostic metadata, not a URL to fetch or republish.
type Metadata struct {
	ID, Name, Description, Version, Author string
	ManifestVersion                        int
	DefaultLocale                          string
	UpdateURL                              string
	Gecko                                  Compatibility
	Android                                Compatibility
}

// Compatibility holds Gecko's optional version bounds as declared by the add-on.
type Compatibility struct {
	StrictMinVersion string
	StrictMaxVersion string
}

type manifest struct {
	Metadata
	icons json.RawMessage
}

type geckoSettings struct {
	ID        string
	UpdateURL string
	Compatibility
}

const metadataLimit = 16 << 10

var (
	geckoID            = regexp.MustCompile(`(?i)^(\{[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\}|[a-z0-9._-]*@[a-z0-9._-]+)$`)
	addonVersion       = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})(\.(0|[1-9][0-9]{0,8})){0,3}$`)
	localeName         = regexp.MustCompile(`^[A-Za-z]{2,8}([-_][A-Za-z0-9]{1,8}){0,5}$`)
	localizedToken     = regexp.MustCompile(`(?i)__MSG_([a-z0-9_@]+?)__`)
	localeSubstitution = regexp.MustCompile(`(?i)\$\$|\$([a-z0-9_@]+)\$|\$[0-9]+`)
	errJSONObject      = errors.New("expected a UTF-8 JSON object with unique keys")
)

func parseManifest(raw []byte) (manifest, error) {
	fields, err := jsonObject(raw)
	if err != nil {
		return manifest{}, errors.New("manifest.json is not a valid, unambiguous JSON object")
	}

	var result manifest
	result.icons = fields["icons"]
	if !decode(fields["manifest_version"], &result.ManifestVersion) ||
		(result.ManifestVersion != 2 && result.ManifestVersion != 3) {
		return manifest{}, errors.New("manifest_version must be 2 or 3")
	}
	if !decode(fields["name"], &result.Name) || strings.TrimSpace(result.Name) == "" || len(result.Name) > metadataLimit {
		return manifest{}, errors.New("manifest name is missing or invalid")
	}
	if !decode(fields["version"], &result.Version) || !ValidVersion(result.Version) {
		return manifest{}, errors.New("manifest version does not follow the Firefox extension version format")
	}
	if !optional(fields["description"], &result.Description) || !optional(fields["author"], &result.Author) ||
		len(result.Description) > metadataLimit || len(result.Author) > metadataLimit {
		return manifest{}, errors.New("manifest description or author is invalid")
	}
	if !optional(fields["default_locale"], &result.DefaultLocale) ||
		(fields["default_locale"] != nil && !localeName.MatchString(result.DefaultLocale)) {
		return manifest{}, errors.New("manifest default_locale is invalid")
	}
	if developer, err := jsonObject(fields["developer"]); err == nil {
		var name string
		if decode(developer["name"], &name) && name != "" && len(name) <= metadataLimit {
			result.Author = name
		}
	}

	modern, android, err := browserSettings(fields["browser_specific_settings"])
	if err != nil {
		return manifest{}, err
	}
	legacy, _, err := browserSettings(fields["applications"])
	if err != nil {
		return manifest{}, err
	}
	if modern != nil && legacy != nil && modern.ID != "" && legacy.ID != "" && modern.ID != legacy.ID {
		return manifest{}, errors.New("manifest has conflicting Gecko extension IDs")
	}
	if modern == nil && legacy == nil && fields["key"] != nil {
		return manifest{}, errors.New("manifest with a Chromium key needs explicit Gecko settings")
	}
	settings := modern
	if settings == nil && result.ManifestVersion == 2 {
		settings = legacy
	}
	if settings != nil {
		result.ID, result.UpdateURL, result.Gecko = settings.ID, settings.UpdateURL, settings.Compatibility
	}
	if result.ID == "" && legacy != nil && legacy.ID != "" {
		if result.ManifestVersion == 3 {
			return manifest{}, errors.New("Manifest V3 must declare its Gecko ID in browser_specific_settings")
		}
		result.ID = legacy.ID
	}
	if android != nil {
		result.Android = android.Compatibility
	}
	return result, nil
}

func browserSettings(raw json.RawMessage) (desktop, android *geckoSettings, err error) {
	if raw == nil {
		return nil, nil, nil
	}
	settings, err := jsonObject(raw)
	if err != nil {
		return nil, nil, errors.New("manifest browser settings are invalid")
	}
	desktop, err = parseGecko(settings["gecko"])
	if err != nil {
		return nil, nil, err
	}
	android, err = parseGecko(settings["gecko_android"])
	return desktop, android, err
}

func parseGecko(raw json.RawMessage) (*geckoSettings, error) {
	if raw == nil {
		return nil, nil
	}
	fields, err := jsonObject(raw)
	if err != nil {
		return nil, errors.New("manifest Gecko settings are invalid")
	}
	var result geckoSettings
	if !optional(fields["id"], &result.ID) || (fields["id"] != nil &&
		!ValidID(result.ID)) {
		return nil, errors.New("manifest Gecko extension ID is invalid")
	}
	if !optional(fields["strict_min_version"], &result.StrictMinVersion) ||
		!optional(fields["strict_max_version"], &result.StrictMaxVersion) ||
		len(result.StrictMinVersion) > metadataLimit || len(result.StrictMaxVersion) > metadataLimit {
		return nil, errors.New("manifest Gecko version bounds are invalid")
	}
	if fields["update_url"] != nil {
		var rawURL string
		if !decode(fields["update_url"], &rawURL) || len(rawURL) > metadataLimit {
			return nil, errors.New("manifest Gecko update URL is invalid")
		}
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Scheme != "https" || parsed.User != nil ||
			!config.ValidURLHost(parsed) || strings.ContainsAny(rawURL, " \\") {
			return nil, errors.New("manifest Gecko update URL must be HTTPS without embedded credentials")
		}
		parsed.RawQuery, parsed.Fragment, parsed.RawFragment, parsed.ForceQuery = "", "", "", false
		result.UpdateURL = parsed.String()
	}
	return &result, nil
}

// ValidID reports whether id meets the validator's Firefox ID rules.
func ValidID(id string) bool { return len(id) <= 80 && geckoID.MatchString(id) }

// ValidVersion reports whether version meets the validator's Firefox version rules.
func ValidVersion(version string) bool { return addonVersion.MatchString(version) }

func localizeManifest(archive *checkedArchive, m *manifest) error {
	var messages map[string]json.RawMessage
	if m.DefaultLocale != "" {
		locale := m.DefaultLocale
		key := "_locales/" + locale + "/messages.json"
		alternate := "_locales/" + strings.NewReplacer("-", "_", "_", "-").Replace(locale) + "/messages.json"
		entry := archive.files[key]
		if key != alternate && archive.files[alternate] != nil {
			if entry != nil {
				return errors.New("manifest default locale has ambiguous messages.json paths")
			}
			entry = archive.files[alternate]
		}
		if entry == nil {
			return errors.New("manifest default locale has no messages.json")
		}
		raw, err := archive.readSmall(entry, archive.rules.locale)
		if err != nil {
			return err
		}
		messages, err = jsonObject(raw)
		if err != nil {
			return errors.New("default locale messages.json is invalid")
		}
		messages, err = caseInsensitiveKeys(messages)
		if err != nil {
			return errors.New("default locale contains duplicate message keys")
		}
	} else {
		for _, entry := range archive.entries {
			if strings.HasPrefix(entry.Name, "_locales/") {
				return errors.New("manifest is missing default_locale for its _locales directory")
			}
		}
	}
	resolve := func(key string) (string, bool) {
		message, err := jsonObject(messages[strings.ToLower(key)])
		if err != nil {
			return "", false
		}
		var value string
		if !decode(message["message"], &value) {
			return "", false
		}
		placeholders, _ := jsonObject(message["placeholders"])
		placeholders, _ = caseInsensitiveKeys(placeholders)
		return substitute(value, localeSubstitution, func(name string) (string, bool) {
			if name == "$$" {
				return "$", true
			}
			placeholder, err := jsonObject(placeholders[strings.ToLower(name)])
			var replacement string
			if err != nil || !decode(placeholder["content"], &replacement) {
				return "", false
			}
			return replacement, true
		})
	}
	var ok bool
	if m.Name, ok = substitute(m.Name, localizedToken, resolve); !ok || strings.TrimSpace(m.Name) == "" {
		return errors.New("manifest name has no valid default-locale translation")
	}
	m.Description, _ = substitute(m.Description, localizedToken, resolve)
	m.Author, _ = substitute(m.Author, localizedToken, resolve)
	return nil
}

func substitute(value string, pattern *regexp.Regexp, lookup func(string) (string, bool)) (string, bool) {
	if len(value) > metadataLimit {
		return "", false
	}
	matches := pattern.FindAllStringSubmatchIndex(value, -1)
	if len(matches) == 0 {
		return value, true
	}
	var result strings.Builder
	position := 0
	for _, match := range matches {
		key := value[match[0]:match[1]]
		if match[2] >= 0 {
			key = value[match[2]:match[3]]
		}
		replacement, ok := lookup(key)
		if !ok || result.Len()+match[0]-position+len(replacement) > metadataLimit {
			return "", false
		}
		result.WriteString(value[position:match[0]])
		result.WriteString(replacement)
		position = match[1]
	}
	if result.Len()+len(value)-position > metadataLimit {
		return "", false
	}
	result.WriteString(value[position:])
	return result.String(), true
}

func jsonObject(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, errJSONObject
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errJSONObject
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil, errJSONObject
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errJSONObject
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, errJSONObject
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errJSONObject
	}
	return fields, nil
}

func caseInsensitiveKeys(fields map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	lower := make(map[string]json.RawMessage, len(fields))
	for key, value := range fields {
		key = strings.ToLower(key)
		if lower[key] != nil {
			return nil, errJSONObject
		}
		lower[key] = value
	}
	return lower, nil
}

func decode(raw json.RawMessage, output any) bool {
	return raw != nil && !bytes.Equal(raw, []byte("null")) && json.Unmarshal(raw, output) == nil
}

func optional(raw json.RawMessage, output any) bool {
	return raw == nil || decode(raw, output)
}
