// Package synchronizer connects artifact providers to the runtime marketplace.
package synchronizer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/download"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/publisher"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

const sourceTimeout = 15 * time.Minute

var (
	errStorage        = errors.New("synchronization storage failure")
	errInvalidPackage = errors.New("invalid Firefox package")
	errFailedSources  = errors.New("synchronization completed with failures")
)

type Service struct {
	RuntimeDir string
	Branding   config.Branding
	Create     providers.Constructor
	Logger     *slog.Logger

	store     *publisher.Store
	processed map[string]map[string]processedArtifact
}

type Summary struct {
	Sources, Discovered, Downloaded, Skipped, Published, Unchanged, Failures int
}

func (s *Summary) add(other Summary) {
	s.Sources += other.Sources
	s.Discovered += other.Discovered
	s.Downloaded += other.Downloaded
	s.Skipped += other.Skipped
	s.Published += other.Published
	s.Unchanged += other.Unchanged
	s.Failures += other.Failures
}

func (s Summary) Log(logger *slog.Logger, message string) {
	logger.Info(message, "sources_processed", s.Sources, "artifacts_discovered", s.Discovered,
		"artifacts_downloaded", s.Downloaded, "artifacts_skipped", s.Skipped,
		"extensions_published", s.Published, "extensions_unchanged", s.Unchanged, "failures", s.Failures)
}

// Once processes enabled sources in the current runtime.
func (s *Service) Once(ctx context.Context, sources []config.Source) (Summary, error) {
	var summary Summary
	if err := s.initialize(ctx); err != nil {
		summary.Failures++
		return summary, err
	}
	for _, source := range sources {
		if ctx.Err() != nil {
			return summary, ctx.Err()
		}
		if source.Enabled {
			summary.add(s.syncSource(ctx, source))
		}
	}
	if ctx.Err() != nil {
		return summary, ctx.Err()
	}
	if summary.Failures != 0 {
		return summary, errFailedSources
	}
	return summary, nil
}

func (s *Service) Close() error {
	if s.store == nil {
		return nil
	}
	err := s.store.Close()
	s.store = nil
	s.processed = nil
	return err
}

func (s *Service) initialize(ctx context.Context) error {
	if s.store != nil {
		return nil
	}
	store, err := publisher.Open(ctx, s.RuntimeDir)
	if err != nil {
		return storageError(ctx)
	}
	if err = store.PublishBranding(ctx, s.Branding); err == nil {
		err = store.Reset(ctx)
	}
	if err != nil {
		store.Close()
		return storageError(ctx)
	}
	s.store = store
	s.processed = make(map[string]map[string]processedArtifact)
	return nil
}

func (s *Service) syncSource(parent context.Context, source config.Source) Summary {
	summary := Summary{Sources: 1}
	ctx, cancel := context.WithTimeout(parent, sourceTimeout)
	defer cancel()
	fail := func(stage string, ordinal int, err error) {
		summary.Failures++
		if s.Logger != nil {
			log := s.Logger.With("source", source.Name, "provider", source.Type,
				"stage", stage, "artifact_number", ordinal, "reason", failureCategory(err))
			if errors.Is(err, errInvalidPackage) {
				// The validator reports archive constraints without paths or manifest values.
				log = log.With("detail", err.Error())
			}
			log.Warn("Synchronization operation failed")
		}
	}

	defer func() {
		if err := s.store.Cleanup(time.Now()); err != nil && s.Logger != nil {
			s.Logger.Warn("Could not clean runtime files")
		}
	}()
	if s.Create == nil {
		fail("create provider", 0, errors.New("provider factory unavailable"))
		return summary
	}
	provider, err := s.Create(source)
	if err != nil || provider == nil {
		fail("create provider", 0, err)
		return summary
	}
	artifacts, err := provider.Discover(ctx)
	if err != nil || ctx.Err() != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		fail("discover", 0, err)
		return summary
	}
	summary.Discovered = len(artifacts)
	key := sourceKey(source)
	previous := s.processed[key]
	next := make(map[string]processedArtifact)
	batch := s.store.Begin()
	var observedPackages []publisher.Result
	seen := make(map[string]bool)
	for i, artifact := range artifacts {
		if err := ctx.Err(); err != nil {
			fail("process", i+1, err)
			break
		}
		if artifact.ID == "" || seen[artifact.ID] || !strings.EqualFold(artifact.SourceName, source.Name) {
			fail("identify artifact", i+1, errors.New("invalid artifact identity"))
			continue
		}
		seen[artifact.ID] = true
		id, observed := fingerprint(artifact.ID), metadataKey(artifact)
		if prior, ok := previous[id]; ok && prior.MetadataHash == observed {
			next[id] = prior
			observedPackages = append(observedPackages, prior.Packages...)
			summary.Skipped++
			continue
		}
		results, downloaded, err := s.processArtifact(ctx, batch, source, provider, artifact)
		if downloaded {
			summary.Downloaded++
		}
		for _, result := range results {
			if result.Unchanged {
				summary.Unchanged++
			} else {
				summary.Published++
			}
		}
		if err != nil {
			fail("process", i+1, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		next[id] = processedArtifact{MetadataHash: observed, Packages: results}
		observedPackages = append(observedPackages, results...)
	}
	if err := batch.Commit(ctx, source.Name, observedPackages, summary.Failures == 0); err != nil {
		fail("commit catalogue", 0, storageError(ctx))
		summary.Published = 0
	} else {
		s.processed[key] = next
	}
	return summary
}

func (s *Service) processArtifact(ctx context.Context, batch *publisher.Batch, source config.Source, provider providers.Provider, target providers.Artifact) (results []publisher.Result, downloaded bool, err error) {
	file, err := os.CreateTemp("", "soukarr-download-")
	if err != nil {
		return nil, false, storageError(ctx)
	}
	defer func() {
		if cleanupErr := errors.Join(file.Close(), os.Remove(file.Name())); cleanupErr != nil && err == nil {
			err = storageError(ctx)
		}
	}()
	if _, _, err := download.Transfer(ctx, provider, target, file, xpi.MaxArchiveSize); err != nil {
		return nil, false, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, true, storageError(ctx)
	}
	artifact, err := xpi.Validate(ctx, file)
	if err != nil {
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		return nil, true, fmt.Errorf("%w: %v", errInvalidPackage, err)
	}
	defer func() {
		if closeErr := artifact.Close(); closeErr != nil && err == nil {
			err = storageError(ctx)
		}
	}()
	if s.Logger != nil {
		for i, pkg := range artifact.Packages() {
			if warning := pkg.CompatibilityWarning(); warning != "" {
				s.Logger.Warn("Package compatibility warning", "source", source.Name, "package_number", i+1, "detail", warning)
			}
		}
	}
	results, err = batch.Prepare(ctx, artifact, publisher.Publication{Source: source, ArtifactName: target.Name})
	if err != nil && !errors.Is(err, publisher.ErrOwnershipConflict) && !errors.Is(err, publisher.ErrVersionConflict) &&
		!errors.Is(err, publisher.ErrAmbiguousIdentity) {
		return nil, true, storageError(ctx)
	}
	return results, true, err
}

func storageError(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errStorage
}

func failureCategory(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, providers.ErrAuthentication), errors.Is(err, providers.ErrPermissions):
		return "authentication or permissions"
	case errors.Is(err, providers.ErrRateLimited):
		return "rate limited"
	case errors.Is(err, providers.ErrNetwork):
		return "network failure"
	case errors.Is(err, download.ErrIntegrity):
		return "download integrity failure"
	case errors.Is(err, download.ErrSizeLimit):
		return "download size limit"
	case errors.Is(err, errInvalidPackage):
		return "invalid Firefox package"
	case errors.Is(err, publisher.ErrVersionConflict):
		return "version conflict"
	case errors.Is(err, publisher.ErrOwnershipConflict):
		return "source ownership conflict"
	case errors.Is(err, publisher.ErrAmbiguousIdentity):
		return publisher.ErrAmbiguousIdentity.Error()
	case errors.Is(err, errStorage), errors.Is(err, download.ErrWrite):
		return "storage failure"
	default:
		return "provider failure"
	}
}
