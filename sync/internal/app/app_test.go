package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

func TestRunReturnsCleanlyOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := Run(ctx, logger, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}); err != nil {
		t.Fatalf("Run returned an error after cancellation: %v", err)
	}
}
