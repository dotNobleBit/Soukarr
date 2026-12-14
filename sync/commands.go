package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/app"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/download"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/synchronizer"
)

const commandUsage = `Diagnostic commands:
  check
  ready
  discover --source ID
  download --source ID --artifact ID --output PATH
  inspect --file PATH
  sync [--source ID]
`

type command struct {
	name, source, artifact, output, file string
}

func parseCommand(args []string) (command, error) {
	if len(args) == 0 {
		return command{}, errors.New("a diagnostic command is required")
	}
	cmd := command{name: args[0]}
	flags := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	// Flag errors can contain arbitrary argument values. Report static usage instead.
	flags.SetOutput(io.Discard)
	switch cmd.name {
	case "-h", "--help":
		return command{}, flag.ErrHelp
	case "check", "ready":
	case "inspect":
		flags.StringVar(&cmd.file, "file", "", "local extension archive")
	case "discover", "download", "sync":
		flags.StringVar(&cmd.source, "source", "", "configured source ID")
	default:
		return command{}, errors.New("unknown command (use --help)")
	}
	if cmd.name == "download" {
		flags.StringVar(&cmd.artifact, "artifact", "", "opaque artifact ID")
		flags.StringVar(&cmd.output, "output", "", "destination file")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return command{}, flag.ErrHelp
		}
		return command{}, errors.New("invalid command arguments (use --help)")
	}
	if flags.NArg() != 0 {
		return command{}, errors.New("unexpected positional arguments (use --help)")
	}
	if (cmd.name == "discover" || cmd.name == "download") && cmd.source == "" {
		return command{}, errors.New("--source is required")
	}
	if cmd.name == "download" && (cmd.artifact == "" || cmd.output == "") {
		return command{}, errors.New("--artifact and --output are required for download")
	}
	if cmd.name == "inspect" && cmd.file == "" {
		return command{}, fmt.Errorf("--file is required for %s", cmd.name)
	}
	if cmd.name == "sync" && flags.NFlag() != 0 && cmd.source == "" {
		return command{}, errors.New("--source must identify an enabled source")
	}
	return cmd, nil
}

func runCommand(ctx context.Context, args []string, out io.Writer, load func() (config.Config, error), create providers.Constructor) error {
	cmd, err := parseCommand(args)
	if errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(out, commandUsage)
		return err
	}
	if err != nil {
		return err
	}
	if cmd.name == "ready" {
		return app.Ready()
	}
	if cmd.name == "inspect" {
		return inspectFile(ctx, out, cmd.file, inspectionStoreURL())
	}
	cfg, err := load()
	if err != nil {
		// The configuration loader reports field names with values removed.
		return fmt.Errorf("invalid synchronization configuration: %w", err)
	}
	if cmd.name == "check" {
		logConfiguration(slog.New(slog.NewTextHandler(out, nil)), cfg)
		return nil
	}
	if cmd.name == "sync" {
		sources := cfg.Sources
		if cmd.source != "" {
			selected, err := selectSource(sources, cmd.source)
			if err != nil {
				return err
			}
			sources = []config.Source{selected}
		}
		logger := slog.New(slog.NewTextHandler(out, nil))
		// A diagnostic run must never reset the live marketplace.
		dir, err := os.MkdirTemp("", "soukarr-check-")
		if err != nil {
			return errors.New("could not create temporary marketplace")
		}
		defer os.RemoveAll(dir)
		service := synchronizer.Service{RuntimeDir: dir, Branding: cfg.Branding, Create: create, Logger: logger}
		defer service.Close()
		summary, err := service.Once(ctx, sources)
		summary.Log(logger, "Synchronization completed")
		return err
	}

	source, err := selectSource(cfg.Sources, cmd.source)
	if err != nil {
		return err
	}
	provider, err := create(source)
	if err != nil {
		return errors.New("could not create a provider for the selected source")
	}
	artifacts, err := provider.Discover(ctx)
	if err != nil || ctx.Err() != nil {
		return operationError(ctx, "artifact discovery failed", err)
	}
	if cmd.name == "discover" {
		return printArtifacts(out, artifacts, source)
	}
	for _, artifact := range artifacts {
		if artifact.ID == cmd.artifact {
			result, err := saveArtifact(ctx, provider, artifact, cmd.output, maxDiagnosticDownload)
			if err != nil {
				return err
			}
			checksum := "upstream checksum unavailable"
			if artifact.SHA256 != "" {
				checksum = "upstream checksum verified"
			}
			_, err = fmt.Fprintf(out, "Downloaded %d bytes. SHA-256 %s (%s).\n", result.size, result.digest, checksum)
			return err
		}
	}
	return errors.New("artifact was not found in the selected source's discovery results")
}

func selectSource(sources []config.Source, id string) (config.Source, error) {
	for _, source := range sources {
		if strings.EqualFold(source.Name, id) {
			if !source.Enabled {
				return config.Source{}, errors.New("selected source is disabled")
			}
			return source, nil
		}
	}
	return config.Source{}, errors.New("unknown source")
}

func printArtifacts(out io.Writer, artifacts []providers.Artifact, source config.Source) error {
	for _, artifact := range artifacts {
		size, digest, created := "unavailable", "unavailable", "unavailable"
		if artifact.Size != nil {
			size = strconv.FormatInt(*artifact.Size, 10)
		}
		if download.ValidSHA256(artifact.SHA256) {
			digest = strings.ToLower(artifact.SHA256)
		}
		if !artifact.CreatedAt.IsZero() {
			created = artifact.CreatedAt.UTC().Format(time.RFC3339Nano)
		}
		_, err := fmt.Fprintf(out, "id=%s name=%s upstream_version=%s size_bytes=%s sha256=%s created_at=%s\n",
			artifactText(artifact.ID, source), artifactText(artifact.Name, source),
			artifactText(artifact.Version, source), size, digest, created)
		if err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out, "Discovered %d artifacts.\n", len(artifacts))
	return err
}

func artifactText(value string, source config.Source) string {
	if value == "" {
		return "unavailable"
	}
	// The provider contract excludes download URLs. Suppress URL-like or
	// credential-bearing text even if upstream uses it as a name or tag.
	if strings.Contains(value, "://") || (strings.Contains(value, "//") && strings.Contains(value, "?")) {
		return "[redacted]"
	}
	for _, sensitive := range []string{source.Token, source.Username, source.Password} {
		if sensitive != "" && strings.Contains(value, sensitive) {
			return "[redacted]"
		}
	}
	return strconv.QuoteToASCII(value)
}

func operationError(ctx context.Context, message string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", message, ctx.Err())
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", message, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", message, context.DeadlineExceeded)
	}
	return errors.New(message)
}
