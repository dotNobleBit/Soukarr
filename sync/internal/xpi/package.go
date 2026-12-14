// Package xpi validates Firefox WebExtension archives without executing,
// modifying, or installing their contents.
package xpi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
)

// Package is an original, structurally validated Firefox extension archive.
// Only a successful Validate call can produce a Package with readable bytes.
type Package struct {
	metadata Metadata
	icon     *Icon
	member   string
	file     *os.File
	size     int64
	digest   [sha256.Size]byte
}

func (p *Package) Metadata() Metadata { return p.metadata }
func (p *Package) Icon() *Icon        { return p.icon }
func (p *Package) Size() int64        { return p.size }
func (p *Package) SHA256() string     { return hex.EncodeToString(p.digest[:]) }

// MemberPath is the validated relative ZIP entry path, or empty for a direct XPI.
func (p *Package) MemberPath() string { return p.member }

// CompatibilityWarning describes a successful validation with limited Firefox
// compatibility information.
func (p *Package) CompatibilityWarning() string {
	if p.metadata.ID == "" {
		return "No Gecko ID declared. Permanent installation and automatic updates may be limited."
	}
	return ""
}

// Reader returns an independent, bounded view of the original package bytes.
// The view is valid until the owning Artifact is closed and needs no close call.
func (p *Package) Reader() (io.Reader, error) {
	if p.file == nil {
		return nil, errors.New("no validated package content")
	}
	return io.NewSectionReader(p.file, 0, p.size), nil
}

// Artifact owns the private temporary files for the package or wrapper.
type Artifact struct {
	dir      string
	files    []*os.File
	packages []*Package
}

func (a *Artifact) Packages() []*Package { return slices.Clone(a.packages) }

// Close closes the files and removes the staging directory. Call it after all
// package readers have finished. A failed Validate call cleans up its own files.
func (a *Artifact) Close() error {
	var result error
	for _, file := range a.files {
		if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			result = errors.Join(result, errors.New("could not close staged archive"))
		}
	}
	if a.dir != "" {
		if err := os.RemoveAll(a.dir); err != nil {
			result = errors.Join(result, errors.New("could not remove staged archive files"))
		}
	}
	return result
}

type limits struct {
	archive, entry, total, manifest, locale, icon int64
	entries, packages                             int
}

// MaxArchiveSize is the largest compressed artifact the validator accepts.
const MaxArchiveSize = 256 << 20

func defaultLimits() limits {
	return limits{
		archive: MaxArchiveSize, entry: 128 << 20, total: 512 << 20,
		manifest: 256 << 10, locale: 512 << 10, icon: 2 << 20,
		entries: 4096, packages: 16,
	}
}

// Validate reads at most the archive limit plus one byte from input. The caller
// owns input and should supply a reader that can unblock on context cancellation.
func Validate(ctx context.Context, input io.Reader) (*Artifact, error) {
	return validate(ctx, input, "", defaultLimits())
}

func validate(ctx context.Context, input io.Reader, tempParent string, rules limits) (_ *Artifact, resultErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(tempParent, "soukarr-xpi-")
	if err != nil {
		return nil, errors.New("could not create a private archive staging directory")
	}
	result := &Artifact{dir: dir}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, result.Close())
		}
	}()

	file, err := result.stage(ctx, input, rules.archive)
	if err != nil {
		return nil, err
	}
	budget := &archiveBudget{remaining: rules.total, entries: rules.entries}
	outer, err := openArchive(ctx, file.file, file.size, rules, budget)
	if err != nil {
		return nil, err
	}
	if outer.files["manifest.json"] != nil {
		if err := loadPackage(outer, file); err != nil {
			return nil, err
		}
		result.packages = append(result.packages, file)
	} else if err := result.loadWrapper(outer); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (a *Artifact) loadWrapper(outer *checkedArchive) error {
	ids := make(map[string]bool)
	for _, entry := range outer.entries {
		var staged *Package
		err := outer.consume(entry, outer.rules.entry, func(input io.Reader) error {
			buffered := bufio.NewReader(input)
			header, err := buffered.Peek(4)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			ext := strings.ToLower(path.Ext(entry.Name))
			candidate := !entry.Mode().IsDir() && (ext == ".xpi" || ext == ".zip" ||
				string(header) == "PK\x03\x04" || string(header) == "PK\x05\x06")
			if !candidate {
				_, err := io.Copy(io.Discard, buffered)
				return err
			}
			if len(a.packages) >= outer.rules.packages {
				return errors.New("artifact contains too many extension packages")
			}
			staged, err = a.stage(outer.ctx, buffered, outer.rules.archive)
			return err
		})
		if err != nil {
			return err
		}
		if staged == nil {
			continue
		}

		child, err := openArchive(outer.ctx, staged.file, staged.size, outer.rules, outer.budget)
		if err == nil {
			err = loadPackage(child, staged)
		}
		if err != nil {
			return fmt.Errorf("wrapper package %d: %w", len(a.packages)+1, err)
		}
		staged.member = entry.Name
		if id := foldPath(staged.metadata.ID); id != "" {
			if ids[id] {
				return errors.New("wrapper contains duplicate extension IDs")
			}
			ids[id] = true
		}
		a.packages = append(a.packages, staged)
	}
	if len(a.packages) == 0 {
		return errors.New("no Firefox extension with a root manifest.json found in the archive")
	}
	return nil
}

func loadPackage(archive *checkedArchive, pkg *Package) error {
	manifest := archive.files["manifest.json"]
	if manifest == nil {
		return errors.New("extension has no root manifest.json; further nested wrappers are unsupported")
	}
	raw, err := archive.readSmall(manifest, archive.rules.manifest)
	if err != nil {
		return fmt.Errorf("manifest.json: %w", err)
	}
	parsed, err := parseManifest(raw)
	if err != nil {
		return err
	}
	if err := localizeManifest(archive, &parsed); err != nil {
		return err
	}
	icon, err := extractIcon(archive, parsed.icons)
	if err != nil {
		return err
	}
	for _, entry := range archive.entries {
		if !archive.verified[entry] {
			if err := archive.consume(entry, archive.rules.entry, discardEntry); err != nil {
				return err
			}
		}
	}
	pkg.metadata, pkg.icon = parsed.Metadata, icon
	return nil
}

func discardEntry(input io.Reader) error {
	_, err := io.Copy(io.Discard, input)
	return err
}

func (a *Artifact) stage(ctx context.Context, input io.Reader, maximum int64) (*Package, error) {
	file, err := os.CreateTemp(a.dir, "archive-")
	if err != nil {
		return nil, errors.New("could not stage archive")
	}
	hash := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(contextReader{ctx, input}, maximum+1))
	closeErr := file.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if size > maximum {
		return nil, errors.New("archive exceeds the compressed size limit")
	}
	if copyErr != nil || closeErr != nil {
		return nil, errors.New("could not read or stage archive contents")
	}
	reader, err := os.Open(file.Name())
	if err != nil {
		return nil, errors.New("could not open staged archive")
	}
	a.files = append(a.files, reader)
	pkg := &Package{file: reader, size: size}
	copy(pkg.digest[:], hash.Sum(nil))
	return pkg, nil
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

type contextReaderAt struct {
	ctx context.Context
	io.ReaderAt
}

func (r contextReaderAt) ReadAt(p []byte, offset int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReaderAt.ReadAt(p, offset)
}
