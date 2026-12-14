package xpi

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	_ "image/gif"  // Register the standard GIF decoder.
	_ "image/jpeg" // Register the standard JPEG decoder.
	"image/png"
	"io"
	"slices"
	"strconv"
	"strings"
)

const (
	maxIconDimension  = 512
	maxIconAttempts   = 8
	preferredIconSize = 128
)

// Icon contains a freshly encoded, square PNG suitable for the marketplace.
// Name is the original archive path for diagnostics. Publish it under a
// locally chosen .png filename rather than using Name as a filesystem path.
type Icon struct {
	name          string
	width, height int
	png           []byte
}

func (i *Icon) Name() string      { return i.name }
func (i *Icon) MediaType() string { return "image/png" }
func (i *Icon) Width() int        { return i.width }
func (i *Icon) Height() int       { return i.height }
func (i *Icon) Reader() io.Reader { return bytes.NewReader(i.png) }

func extractIcon(archive *checkedArchive, raw []byte) (*Icon, error) {
	fields, err := jsonObject(raw)
	if err != nil {
		return nil, nil
	}
	type candidate struct {
		size int
		name string
	}
	candidates := make([]candidate, 0, len(fields))
	for key, value := range fields {
		size, err := strconv.Atoi(key)
		var name string
		if err != nil || size <= 0 || size > maxIconDimension || !decode(value, &name) ||
			!safeArchivePath(name) || strings.ContainsAny(name, "#%") {
			continue
		}
		if entry := archive.files[name]; entry != nil && !archive.verified[entry] &&
			entry.UncompressedSize64 <= uint64(archive.rules.icon) {
			candidates = append(candidates, candidate{size, name})
		}
	}
	score := func(size int) int {
		if size >= preferredIconSize {
			return size - preferredIconSize
		}
		return maxIconDimension - size
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if difference := score(a.size) - score(b.size); difference != 0 {
			return difference
		}
		return strings.Compare(a.name, b.name)
	})
	tried := make(map[string]bool)
	for _, candidate := range candidates {
		if tried[candidate.name] {
			continue
		}
		if len(tried) == maxIconAttempts {
			break
		}
		tried[candidate.name] = true
		raw, err := archive.readSmall(archive.files[candidate.name], archive.rules.icon)
		if errors.Is(err, errEntryLimit) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if icon := decodeIcon(candidate.name, raw); icon != nil {
			return icon, nil
		}
	}
	return nil, nil
}

func decodeIcon(name string, raw []byte) *Icon {
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || (format != "png" && format != "jpeg" && format != "gif") ||
		config.Width <= 0 || config.Width != config.Height || config.Width > maxIconDimension {
		return nil
	}
	pixels, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil || pixels.Bounds().Dx() != config.Width || pixels.Bounds().Dy() != config.Height {
		return nil
	}
	// Decoding is bounded to 512² pixels (at most 2 MiB at 16 bits per channel).
	// Re-encode from pixels so metadata, extra frames and trailing data are
	// never copied into files a publisher might expose to the frontend.
	raster := image.NewNRGBA(image.Rect(0, 0, config.Width, config.Height))
	draw.Draw(raster, raster.Bounds(), pixels, pixels.Bounds().Min, draw.Src)
	var normalized bytes.Buffer
	if err := png.Encode(&normalized, raster); err != nil {
		return nil
	}
	return &Icon{name: name, width: config.Width, height: config.Height, png: normalized.Bytes()}
}
