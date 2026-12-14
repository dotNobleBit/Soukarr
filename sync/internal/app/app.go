package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
)

const RuntimeDir = "/dev/shm/soukarr"

// Ready checks the files published before the first discovery pass.
func Ready() error {
	for _, name := range []string{"config.json", "catalogue.json"} {
		if info, err := os.Lstat(RuntimeDir + "/public/" + name); err != nil || !info.Mode().IsRegular() {
			return errors.New("marketplace is not ready")
		}
	}
	return nil
}

// Run reports the service lifecycle around the daemon's work.
func Run(ctx context.Context, logger *slog.Logger, daemon func(context.Context) error) error {
	logger.Info("Synchronization service started")
	err := daemon(ctx)
	if err == nil {
		logger.Info("Synchronization service shutting down gracefully")
	}
	return err
}
