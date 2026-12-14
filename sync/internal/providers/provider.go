// Package providers defines how the synchronization service discovers and downloads artifacts.
package providers

import (
	"context"
	"errors"
	"io"
	"time"
)

// Artifact describes a download that may contain one or more extensions.
// It carries metadata only. Keep credentials, headers, and authenticated
// download URLs inside the provider.
type Artifact struct {
	ID         string    // Opaque provider-specific identifier.
	Name       string    // Original artifact filename or upstream name.
	SourceName string    // Configured source identifier.
	Version    string    // Informational upstream version or tag. Empty when unknown.
	Size       *int64    // Expected size in bytes. Nil when unknown.
	SHA256     string    // Expected hex-encoded digest. Empty when unknown.
	CreatedAt  time.Time // Zero when unknown.
}

var errIncomplete = errors.New("incomplete upstream discovery")

// Provider discovers and downloads artifacts for one configured source.
// Implementations must respect context cancellation in both operations,
// including while streaming the download. They must keep authentication and
// download URLs private and avoid logging credentials or sensitive URLs.
// Archive extraction, manifest validation, and publishing belong to the caller's
// processing pipeline. Extension versions come from manifest.json. Upstream
// digests supply integrity metadata and cannot establish publisher authenticity.
type Provider interface {
	// Discover returns matching artifacts, handling upstream filtering and
	// pagination without downloading package contents. A nil error means
	// the entire result is authoritative, including an empty list.
	Discover(ctx context.Context) ([]Artifact, error)

	// Download streams an artifact owned by this source and rejects artifacts
	// that belong to another source. Source identifiers are case-insensitive.
	// On success the caller owns the reader and must close it.
	Download(ctx context.Context, artifact Artifact) (io.ReadCloser, error)
}
