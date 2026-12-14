// Package download streams and verifies provider artifacts.
package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

const MaxSize = 1 << 30 // 1 GiB

var (
	ErrIntegrity = errors.New("download integrity failure")
	ErrSizeLimit = errors.New("artifact exceeds the download size limit")
	ErrWrite     = errors.New("could not write the staged download")
)

// Transfer verifies upstream size and SHA-256 metadata while writing. The caller
// owns the destination and must discard its contents when Transfer fails.
func Transfer(ctx context.Context, provider providers.Provider, artifact providers.Artifact, dst io.Writer, limit int64) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	if artifact.Size != nil && *artifact.Size > limit {
		return 0, "", ErrSizeLimit
	}
	if artifact.Size != nil && *artifact.Size < 0 {
		return 0, "", fmt.Errorf("%w: upstream size metadata is invalid", ErrIntegrity)
	}
	if artifact.SHA256 != "" && !ValidSHA256(artifact.SHA256) {
		return 0, "", fmt.Errorf("%w: upstream SHA-256 metadata is invalid", ErrIntegrity)
	}

	body, err := provider.Download(ctx, artifact)
	if err != nil {
		return 0, "", transferError(ctx, "could not open artifact download", err)
	}
	if body == nil {
		return 0, "", errors.New("provider returned no download stream")
	}

	hash := sha256.New()
	writer := &checkedWriter{destination: dst}
	reader := io.LimitReader(contextReader{ctx, body}, limit+1)
	size, copyErr := io.Copy(io.MultiWriter(writer, hash), reader)
	closeErr := body.Close()
	if ctx.Err() != nil || copyErr != nil {
		if ctx.Err() == nil && writer.failed {
			return 0, "", fmt.Errorf("could not stream artifact download: %w", ErrWrite)
		}
		return 0, "", transferError(ctx, "could not stream artifact download", copyErr)
	}
	if closeErr != nil {
		return 0, "", transferError(ctx, "could not close artifact download", closeErr)
	}
	if size > limit {
		return 0, "", ErrSizeLimit
	}
	if artifact.Size != nil && size != *artifact.Size {
		return 0, "", fmt.Errorf("%w: artifact size does not match upstream metadata", ErrIntegrity)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if artifact.SHA256 != "" && !strings.EqualFold(digest, artifact.SHA256) {
		return 0, "", fmt.Errorf("%w: artifact SHA-256 does not match upstream metadata", ErrIntegrity)
	}
	return size, digest, nil
}

func ValidSHA256(value string) bool {
	if len(value) != 2*sha256.Size {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func transferError(ctx context.Context, message string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", message, ctx.Err())
	}
	for _, category := range []error{context.Canceled, context.DeadlineExceeded,
		providers.ErrAuthentication, providers.ErrPermissions, providers.ErrRateLimited, providers.ErrNetwork} {
		if errors.Is(err, category) {
			return fmt.Errorf("%s: %w", message, category)
		}
	}
	return errors.New(message)
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

type checkedWriter struct {
	destination io.Writer
	failed      bool
}

func (w *checkedWriter) Write(p []byte) (int, error) {
	n, err := w.destination.Write(p)
	w.failed = err != nil || n != len(p)
	return n, err
}
