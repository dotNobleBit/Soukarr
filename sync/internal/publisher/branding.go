package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

const brandingPath = "public/config.json"

type publicConfig struct {
	SchemaVersion int `json:"schema_version"`
	config.Branding
}

// PublishBranding writes the allowlisted frontend configuration independently
// of the catalogue. A zero Branding uses the built-in defaults.
func (s *Store) PublishBranding(ctx context.Context, branding config.Branding) error {
	if s.root == nil {
		return errors.New("extension store is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	body, err := json.MarshalIndent(publicConfig{SchemaVersion: 1, Branding: branding.WithDefaults()}, "", "  ")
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
	return s.replace(temp, brandingPath)
}
