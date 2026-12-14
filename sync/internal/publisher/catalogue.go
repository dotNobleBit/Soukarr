package publisher

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"
)

const cataloguePath = "public/catalogue.json"

type catalogue struct {
	SchemaVersion int                  `json:"schema_version"`
	GeneratedAt   time.Time            `json:"generated_at"`
	Extensions    []catalogueExtension `json:"extensions"`
}

type catalogueExtension struct {
	ID          string            `json:"id"`
	GeckoID     *string           `json:"gecko_id"`
	Name        string            `json:"name"`
	Description *string           `json:"description"`
	Version     string            `json:"version"`
	Author      *string           `json:"author"`
	Source      Source            `json:"source"`
	Icon        *string           `json:"icon"`
	Download    catalogueDownload `json:"download"`
	PublishedAt time.Time         `json:"published_at"`
}

type catalogueDownload struct {
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func nullable(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func (s *Store) buildCatalogue(latest map[string]record) (catalogue, error) {
	result := catalogue{SchemaVersion: 1, GeneratedAt: time.Now().UTC(), Extensions: make([]catalogueExtension, 0, len(latest))}
	for _, rec := range latest {
		info, err := s.root.Lstat(publicPath(rec.PackagePath))
		if err != nil || !info.Mode().IsRegular() || info.Size() != rec.Size {
			return catalogue{}, errors.New("catalogue package is missing or has an unexpected size")
		}
		var icon *string
		if rec.IconPath != "" {
			info, err := s.root.Lstat(publicPath(rec.IconPath))
			if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxIcon {
				return catalogue{}, errors.New("catalogue icon is missing or has an unexpected size")
			}
			url := "/" + rec.IconPath
			icon = &url
		}
		result.Extensions = append(result.Extensions, catalogueExtension{
			ID: rec.ID, GeckoID: nullable(rec.GeckoID), Name: rec.Name, Description: nullable(rec.Description), Version: rec.Version,
			Author: nullable(rec.Author), Source: rec.Source, Icon: icon, PublishedAt: rec.PublishedAt,
			Download: catalogueDownload{URL: "/" + rec.PackagePath, Size: rec.Size, SHA256: rec.SHA256},
		})
	}
	slices.SortFunc(result.Extensions, func(a, b catalogueExtension) int {
		if order := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return result, nil
}
