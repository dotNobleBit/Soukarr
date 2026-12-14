package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/app"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/synchronizer"
)

func main() {
	os.Exit(run())
}

func run() int {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 {
		if err := runCommand(ctx, os.Args[1:], os.Stdout, config.Load, createProvider); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	cfg, err := config.Load()
	if err != nil {
		logger.Error("Invalid synchronization configuration", "error", err)
		return 1
	}
	logConfiguration(logger, cfg)

	service := synchronizer.Service{RuntimeDir: app.RuntimeDir, Branding: cfg.Branding, Create: createProvider, Logger: logger}
	if err := app.Run(ctx, logger, func(ctx context.Context) error {
		return service.Daemon(ctx, cfg)
	}); err != nil {
		logger.Error("Synchronization service failed", "error", err)
		return 1
	}
	return 0
}

func createProvider(source config.Source) (providers.Provider, error) {
	factory, err := providers.NewFactory()
	if err != nil {
		return nil, err
	}
	return factory.Create(source)
}

func logConfiguration(logger *slog.Logger, cfg config.Config) {
	enabled := 0
	for _, source := range cfg.Sources {
		if source.Enabled {
			enabled++
		}
	}
	logger.Info("Configuration loaded", "enabled_sources", enabled, "sync_interval", cfg.SyncInterval)
	for _, source := range cfg.Sources {
		if source.Enabled {
			logger.Info("Source configured", "name", source.Name, "type", source.Type,
				"mode", source.Mode, "interval", source.Interval)
		}
	}
}
