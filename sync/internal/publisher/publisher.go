// Package publisher publishes structurally validated Firefox packages and a
// static catalogue.
package publisher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strings"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

type Publication struct {
	Source       config.Source
	ArtifactName string
}

type Result struct {
	ID, Version, SHA256 string
	Unchanged           bool
}

// Batch holds tentative ownership and version decisions for one source.
// The scheduler serializes batches. Only Commit changes the live catalogue.
type Batch struct {
	store *Store
	index inventoryIndex
}

func (s *Store) Begin() *Batch { return &Batch{store: s, index: s.index.clone()} }

var (
	ErrOwnershipConflict = errors.New("is already owned by a different source or spelling")
	ErrVersionConflict   = errors.New("already has different contents")
	ErrAmbiguousIdentity = errors.New("ambiguous extension identity; check the package path or configure a unique source IDENTITIES mapping")
)

// Prepare preflights the complete wrapper before installing any validated files.
func (b *Batch) Prepare(ctx context.Context, artifact *xpi.Artifact, publication Publication) ([]Result, error) {
	s := b.store
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	source := Source{
		Name: publication.Source.Name, Type: publication.Source.Type,
		DownloadButtonType: publication.Source.DownloadButtonType,
	}
	if !publication.Source.Enabled || !validSource(source) {
		return nil, errors.New("invalid publication source or provenance")
	}
	if artifact == nil || len(artifact.Packages()) == 0 {
		return nil, errors.New("publication requires a validated artifact")
	}

	packages := artifact.Packages()
	index := b.index
	type plannedPackage struct {
		pkg       *xpi.Package
		rec       record
		unchanged bool
	}
	plan := make([]plannedPackage, 0, len(packages))
	selected := make(map[string]bool)
	gecko := make(map[string]bool)
	now := time.Now().UTC()
	for _, pkg := range packages {
		metadata := pkg.Metadata()
		version, err := parseVersion(metadata.Version)
		if err != nil || (metadata.ID != "" && !xpi.ValidID(metadata.ID)) || pkg.Size() <= 0 || pkg.Size() > maxPackage ||
			!digestPattern.MatchString(pkg.SHA256()) {
			return nil, errors.New("publication requires a valid package identity, version and digest")
		}
		identity, err := index.identify(pkg, version, publication)
		if err != nil {
			return nil, err
		}
		id := strings.ToLower(identity.id)
		if selected[id] || metadata.ID != "" && gecko[strings.ToLower(metadata.ID)] {
			return nil, ErrAmbiguousIdentity
		}
		selected[id] = true
		gecko[strings.ToLower(metadata.ID)] = true
		entrySource := source
		previous, exists := index.owners[id]
		if exists && !previous.matches(identity.id, source) {
			return nil, fmt.Errorf("extension ID %q %w", identity.id, ErrOwnershipConflict)
		}
		if !internalID(id) {
			identity.scope = ""
		}
		if exists {
			if previous.scope != identity.scope || previous.geckoID != "" && metadata.ID != "" && previous.geckoID != metadata.ID {
				return nil, ErrOwnershipConflict
			}
			if previous.guard != identity.guard {
				return nil, ErrAmbiguousIdentity
			}
			entrySource = previous.source
		}
		if associated, ok := index.gecko[strings.ToLower(metadata.ID)]; ok && associated.id != identity.id {
			return nil, ErrOwnershipConflict
		}
		if existing, ok := index.latest[id]; ok {
			switch compareVersion(version, existing.versionKey) {
			case -1:
				// A lower version is never eligible again during this runtime.
				plan = append(plan, plannedPackage{nil, record{ID: identity.id, Version: metadata.Version, SHA256: pkg.SHA256()}, true})
				continue
			case 0:
				if existing.SHA256 != pkg.SHA256() || existing.Size != pkg.Size() {
					return nil, ErrVersionConflict
				}
				plan = append(plan, plannedPackage{pkg, existing, true})
				continue
			}
		}
		if previous.geckoID != "" && metadata.ID == "" {
			return nil, ErrOwnershipConflict
		}
		rec := record{
			ID: identity.id, GeckoID: metadata.ID, IdentityScope: identity.scope, IdentityGuard: identity.guard,
			Version: metadata.Version, versionKey: version,
			Name:        redactDisplay(metadata.Name, publication.Source),
			Description: redactDisplay(metadata.Description, publication.Source),
			Author:      redactDisplay(metadata.Author, publication.Source),
			Size:        pkg.Size(), SHA256: pkg.SHA256(), PackagePath: packagePath(pkg.SHA256()),
			Source:      entrySource,
			PublishedAt: now,
		}
		plan = append(plan, plannedPackage{pkg, rec, false})
	}

	results := make([]Result, 0, len(plan))
	for i, item := range plan {
		rec := item.rec
		if item.pkg != nil {
			if err := s.publishPackage(ctx, item.pkg, rec); err != nil {
				return nil, err
			}
			if icon := item.pkg.Icon(); icon != nil {
				location, err := s.publishIcon(ctx, icon)
				if err != nil {
					return nil, err
				}
				plan[i].rec.IconPath = location
			}
		}
		results = append(results, Result{rec.ID, rec.Version, rec.SHA256, item.unchanged})
	}
	for _, item := range plan {
		if !item.unchanged {
			index.add(item.rec)
		}
	}
	return results, nil
}

func (s *Store) publishPackage(ctx context.Context, pkg *xpi.Package, rec record) error {
	input, err := pkg.Reader()
	if err != nil {
		return err
	}
	return s.publishBlob(ctx, input, publicPath(rec.PackagePath), rec.Size, rec.SHA256)
}

func (s *Store) publishIcon(ctx context.Context, icon *xpi.Icon) (string, error) {
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, icon.Reader()}, maxIcon+1))
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil || len(data) > maxIcon || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return "", errors.New("invalid validated icon data")
	}
	sha := fmt.Sprintf("%x", sha256.Sum256(data))
	location := iconPath(sha)
	return location, s.publishBlob(ctx, bytes.NewReader(data), publicPath(location), int64(len(data)), sha)
}

func (s *Store) publishBlob(ctx context.Context, input io.Reader, destination string, size int64, sha string) error {
	limited := &io.LimitedReader{R: contextReader{ctx, input}, N: size + 1}
	hash := sha256.New()
	temp, err := s.stage(io.TeeReader(limited, hash), 0o444)
	if err != nil {
		return err
	}
	defer s.root.Remove(temp)
	if limited.N != 1 || fmt.Sprintf("%x", hash.Sum(nil)) != sha {
		return errors.New("package size or SHA-256 changed while copying")
	}
	return s.linkBlob(ctx, temp, destination, size, sha)
}

// Commit removes missing items only after an authoritative, error-free pass.
// Results include unchanged artifacts, so a second artifact can keep an item live.
func (b *Batch) Commit(ctx context.Context, source string, results []Result, complete bool) error {
	s := b.store
	active := maps.Clone(s.active)
	if complete {
		for id, rec := range active {
			if strings.EqualFold(rec.Source.Name, source) {
				delete(active, id)
			}
		}
	}
	for _, result := range results {
		key := strings.ToLower(result.ID)
		rec, ok := b.index.latest[key]
		if ok && rec.SHA256 == result.SHA256 {
			active[key] = rec
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !maps.Equal(active, s.active) {
		if err := s.commit(ctx, active); err != nil {
			return err
		}
	}
	s.index = b.index
	return nil
}

func (s *Store) commit(ctx context.Context, active map[string]record) error {
	cat, err := s.buildCatalogue(active)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	temp, err := s.stage(bytes.NewReader(append(body, '\n')), 0o644)
	if err != nil {
		return err
	}
	defer s.root.Remove(temp)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.replace(temp, cataloguePath); err != nil {
		return err
	}
	// Only files that actually appeared in a catalogue need a grace period.
	// Cleanup checks live paths too, since different entries can share a blob.
	deadline := time.Now().Add(gracePeriod)
	for id, old := range s.active {
		if old.PackagePath != active[id].PackagePath {
			s.retired[publicPath(old.PackagePath)] = deadline
		}
		if old.IconPath != "" && old.IconPath != active[id].IconPath {
			s.retired[publicPath(old.IconPath)] = deadline
		}
	}
	s.active = active
	return nil
}

var displayURL = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://|www\.)[^\s<>"']+`)

func redactDisplay(value string, source config.Source) string {
	value = displayURL.ReplaceAllString(value, "[redacted]")
	for _, secret := range []string{source.URL, source.APIURL, source.Token, source.Password, source.Username} {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	return value
}
