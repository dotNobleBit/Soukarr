package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/download"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

const maxDiagnosticDownload = download.MaxSize

type downloadResult struct {
	size   int64
	digest string
}

func saveArtifact(ctx context.Context, provider providers.Provider, artifact providers.Artifact, output string, limit int64) (downloadResult, error) {
	if err := ctx.Err(); err != nil {
		return downloadResult{}, operationError(ctx, "download failed", err)
	}
	if _, err := os.Lstat(output); err == nil {
		return downloadResult{}, errors.New("destination already exists")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return downloadResult{}, errors.New("could not inspect the destination")
	}

	file, err := os.CreateTemp(filepath.Dir(output), ".extension-download-*")
	if err != nil {
		return downloadResult{}, errors.New("could not create a temporary file in the destination directory")
	}
	defer os.Remove(file.Name())
	defer file.Close()

	size, digest, err := download.Transfer(ctx, provider, artifact, file, limit)
	if err != nil {
		return downloadResult{}, err
	}
	if err := file.Close(); err != nil {
		return downloadResult{}, errors.New("could not close the temporary download")
	}
	if err := ctx.Err(); err != nil {
		return downloadResult{}, operationError(ctx, "download failed", err)
	}
	// The destination appears atomically. Link fails if another process has
	// created the destination since the check above.
	if err := os.Link(file.Name(), output); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return downloadResult{}, errors.New("destination already exists")
		}
		return downloadResult{}, errors.New("could not publish the download with a hard link")
	}
	return downloadResult{size: size, digest: digest}, nil
}
