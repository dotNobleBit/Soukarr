package publisher

import (
	"maps"
	"regexp"
	"strings"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

const (
	maxPackage = xpi.MaxArchiveSize
	maxIcon    = 2 << 20
)

type Source struct {
	Name               string            `json:"name"`
	Type               config.SourceType `json:"type"`
	DownloadButtonType string            `json:"download_button_type,omitempty"`
}

type record struct {
	versionKey                                versionKey
	ID, GeckoID, IdentityScope, IdentityGuard string
	Version, Name, Description, Author        string
	Size                                      int64
	SHA256, PackagePath, IconPath             string
	Source                                    Source
	PublishedAt                               time.Time
}

var (
	digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	sourcePattern = regexp.MustCompile(`^[a-zA-Z0-9]+$`)
)

func packagePath(digest string) string  { return "extensions/" + digest + ".xpi" }
func iconPath(digest string) string     { return "assets/icons/" + digest + ".png" }
func publicPath(relative string) string { return "public/" + relative }

func validSource(s Source) bool {
	return sourcePattern.MatchString(s.Name) &&
		(s.Type == config.GitHub || s.Type == config.GitLab || s.Type == config.HTTP)
}

type owner struct {
	id, scope, guard, geckoID string
	source                    Source
}

// Keep the highest accepted version and ownership even after deletion.
// Lower versions can never become eligible in this process.
type inventoryIndex struct {
	owners map[string]owner
	latest map[string]record
	gecko  map[string]owner
}

func (index inventoryIndex) clone() inventoryIndex {
	return inventoryIndex{maps.Clone(index.owners), maps.Clone(index.latest), maps.Clone(index.gecko)}
}

func (index inventoryIndex) add(rec record) {
	id := strings.ToLower(rec.ID)
	entry := owner{id: rec.ID, source: rec.Source, scope: rec.IdentityScope, guard: rec.IdentityGuard, geckoID: rec.GeckoID}
	if rec.GeckoID != "" {
		index.gecko[strings.ToLower(rec.GeckoID)] = entry
	}
	index.owners[id] = entry
	index.latest[id] = rec
}

func (o owner) matches(id string, source Source) bool {
	return o.id == id && o.source.Type == source.Type && strings.EqualFold(o.source.Name, source.Name)
}
