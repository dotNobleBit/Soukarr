package publisher

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

const catalogueIDPrefix = "soukarr-"

var assetTokens = regexp.MustCompile(`[^_-]+`)

func internalID(id string) bool {
	digest, ok := strings.CutPrefix(id, catalogueIDPrefix)
	return ok && digestPattern.MatchString(digest)
}

func identityHash(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func identityEndpoint(value string, repository bool) string {
	endpoint, err := url.Parse(value)
	if err != nil {
		return ""
	}
	endpoint.User, endpoint.RawQuery, endpoint.Fragment, endpoint.RawFragment, endpoint.ForceQuery = nil, "", "", "", false
	endpoint.Host = strings.ToLower(endpoint.Host)
	if repository {
		endpoint.Path = strings.TrimSuffix(strings.TrimRight(endpoint.Path, "/"), ".git")
		endpoint.RawPath = ""
	} else {
		endpoint.Path = strings.TrimRight(endpoint.Path, "/")
	}
	return endpoint.String()
}

func identityScope(source config.Source) string {
	return identityHash(strings.ToLower(source.Name), string(source.Type), string(source.Mode), source.Branch,
		identityEndpoint(source.URL, source.Type != config.HTTP), identityEndpoint(source.APIURL, false))
}

func safeAssetName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 1024 &&
		utf8.ValidString(name) && !strings.ContainsAny(name, "/\\:?#") &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}

// Normalize only a whole filename token equal to the manifest version. Keep
// the token position, separators, optional v prefix, suffix and extension.
func versionedName(filename string, version versionKey) (string, error) {
	extension := path.Ext(filename)
	stem := strings.TrimSuffix(filename, extension)
	var match []int
	for _, token := range assetTokens.FindAllStringIndex(stem, -1) {
		start, end := token[0], token[1]
		value := stem[start:end]
		if len(value) > 1 && (value[0] == 'v' || value[0] == 'V') {
			start++
		}
		candidate, err := parseVersion(stem[start:end])
		if err != nil || candidate != version {
			continue
		}
		if match != nil || token[0] == 0 && end == len(stem) {
			return "", ErrAmbiguousIdentity
		}
		match = []int{start, end}
	}
	if match == nil {
		return filename, nil
	}
	// NUL cannot occur in a validated package path.
	return stem[:match[0]] + "\x00" + stem[match[1]:] + extension, nil
}

type packageIdentity struct {
	id, scope, guard string
}

func (index inventoryIndex) identify(pkg *xpi.Package, version versionKey, publication Publication) (packageIdentity, error) {
	meta := pkg.Metadata()
	asset := publication.ArtifactName
	scope := identityScope(publication.Source)
	member := pkg.MemberPath()
	var mapping string
	if safeAssetName(asset) && len(publication.Source.Identities) != 0 {
		selector := "asset/" + asset
		if member != "" {
			selector = "member/" + asset + "/" + member
		}
		for _, rule := range publication.Source.Identities {
			match, _ := path.Match(rule.Pattern, selector)
			if match {
				if mapping != "" {
					return packageIdentity{}, ErrAmbiguousIdentity
				}
				mapping = rule.Key
			}
		}
	}
	if mapping != "" {
		id := mapping
		if internalID(mapping) {
			prior, exists := index.owners[id]
			if !exists || prior.scope != scope {
				return packageIdentity{}, ErrAmbiguousIdentity
			}
		} else {
			id = catalogueIDPrefix + identityHash(scope, "mapped", mapping)
		}
		prior, exists := index.owners[id]
		if meta.ID == "" || exists {
			return packageIdentity{id: id, scope: scope, guard: prior.guard}, nil
		}
	}
	if meta.ID != "" {
		if previous, ok := index.gecko[strings.ToLower(meta.ID)]; ok {
			return packageIdentity{id: previous.id, scope: scope, guard: previous.guard}, nil
		}
		return packageIdentity{id: meta.ID}, nil
	}
	if !safeAssetName(asset) {
		return packageIdentity{}, ErrAmbiguousIdentity
	}
	normalized, err := versionedName(asset, version)
	if err != nil {
		return packageIdentity{}, err
	}
	if member != "" {
		dir, name := path.Split(member)
		normalizedMember, err := versionedName(name, version)
		if err != nil {
			return packageIdentity{}, err
		}
		member = dir + normalizedMember
	}
	id := catalogueIDPrefix + identityHash(scope, "path", normalized, member)
	return packageIdentity{id: id, scope: scope, guard: identityHash(meta.Name)}, nil
}
