package xpi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
)

const mv3Manifest = `{"manifest_version":3,"name":"Firefox Tool","version":"2.100000.0.4","browser_specific_settings":{"gecko":{"id":"tool@internal"}}}`
const mv2Manifest = `{"manifest_version":2,"name":"Legacy Tool","version":"1","applications":{"gecko":{"id":"{daf44bf7-a45e-4450-979c-91cf07434c3d}","strict_min_version":"115.0","strict_max_version":"140.*"}}}`

type zipEntry struct {
	name string
	data []byte
	mode fs.FileMode
}

func archiveBytes(t testing.TB, entries ...zipEntry) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}
		w, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func makeExtension(t testing.TB, manifest string, entries ...zipEntry) []byte {
	t.Helper()
	return archiveBytes(t, append([]zipEntry{{name: "manifest.json", data: []byte(manifest)}}, entries...)...)
}

func TestDirectAndWrappedPackages(t *testing.T) {
	modern := makeExtension(t, mv3Manifest, zipEntry{name: "background.js", data: []byte("not executed")})
	legacy := makeExtension(t, mv2Manifest)
	wrapper := archiveBytes(t,
		zipEntry{name: "build/", mode: fs.ModeDir | 0o755},
		zipEntry{name: "build/tool.xpi", data: modern},
		zipEntry{name: "dist/wxt-firefox.zip", data: legacy},
		zipEntry{name: "notes.txt", data: []byte("artifact details")},
	)
	contentIdentified := archiveBytes(t, zipEntry{name: "build/opaque.data", data: modern})
	for _, tt := range []struct {
		name     string
		input    []byte
		packages [][]byte
		ids      []string
	}{
		{"direct XPI", modern, [][]byte{modern}, []string{"tool@internal"}},
		{"direct WXT ZIP", legacy, [][]byte{legacy}, []string{"{daf44bf7-a45e-4450-979c-91cf07434c3d}"}},
		{"CI wrapper", wrapper, [][]byte{modern, legacy}, []string{"tool@internal", "{daf44bf7-a45e-4450-979c-91cf07434c3d}"}},
		{"discovery by contents", contentIdentified, [][]byte{modern}, []string{"tool@internal"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			temp := t.TempDir()
			artifact, err := validate(t.Context(), bytes.NewReader(tt.input), temp, defaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer artifact.Close()
			packages := artifact.Packages()
			if len(packages) != len(tt.packages) {
				t.Fatalf("got %d packages, want %d", len(packages), len(tt.packages))
			}
			for i, pkg := range packages {
				m := pkg.Metadata()
				if m.ID != tt.ids[i] {
					t.Fatalf("package %d ID = %q", i, m.ID)
				}
				if m.ID[0] == '{' && (m.ManifestVersion != 2 || m.Gecko.StrictMinVersion != "115.0" || m.Gecko.StrictMaxVersion != "140.*") {
					t.Errorf("missing legacy metadata: %+v", m)
				}
				reader, err := pkg.Reader()
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(reader)
				if err != nil || !bytes.Equal(got, tt.packages[i]) || pkg.Size() != int64(len(got)) ||
					pkg.SHA256() != fmt.Sprintf("%x", sha256.Sum256(tt.packages[i])) {
					t.Fatal("validated bytes, size or digest did not match the original")
				}
			}
			if err := artifact.Close(); err != nil {
				t.Fatal(err)
			}
			assertNoFiles(t, temp)
		})
	}
}

func TestWrapperWithNoGeckoIDs(t *testing.T) {
	raw := makeExtension(t, `{"manifest_version":2,"name":"Generic extension","version":"1"}`)
	wrapper := archiveBytes(t, zipEntry{name: "one.xpi", data: raw}, zipEntry{name: "nested/two.zip", data: raw})
	artifact, err := Validate(t.Context(), bytes.NewReader(wrapper))
	if err != nil {
		t.Fatal(err)
	}
	defer artifact.Close()
	packages := artifact.Packages()
	if len(packages) != 2 || packages[0].MemberPath() != "one.xpi" || packages[1].MemberPath() != "nested/two.zip" {
		t.Fatalf("wrong members: %v", packages)
	}
	for _, pkg := range packages {
		if pkg.Metadata().ID != "" || pkg.CompatibilityWarning() == "" {
			t.Fatal("expected an ID-less package with a compatibility warning")
		}
		reader, err := pkg.Reader()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatal("original package bytes changed")
		}
	}
}

func TestUnsafeArtifacts(t *testing.T) {
	valid := makeExtension(t, mv3Manifest)
	ambiguousEnd := bytes.Clone(valid)
	comment := make([]byte, zipEndHeader+1)
	copy(comment, "PK\x05\x06")
	binary.LittleEndian.PutUint16(ambiguousEnd[len(ambiguousEnd)-2:], uint16(len(comment)))
	ambiguousEnd = append(ambiguousEnd, comment...)
	withEntry := func(name string) []byte {
		return makeExtension(t, mv3Manifest, zipEntry{name: name, data: []byte("data")})
	}
	mutate := func(signature []byte, offset int, value byte) []byte {
		data := bytes.Clone(valid)
		position := bytes.Index(data, signature)
		if position < 0 {
			t.Fatal("test archive header not found")
		}
		data[position+offset] = value
		return data
	}

	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"missing manifest", archiveBytes(t, zipEntry{name: "project/manifest.json", data: []byte(mv3Manifest)}), "root manifest"},
		{"malformed manifest", makeExtension(t, `{"name"`), "manifest.json"},
		{"Chrome-only package", makeExtension(t, `{"manifest_version":3,"name":"Chrome","version":"1","key":"chrome-key"}`), "explicit Gecko"},
		{"traversal", withEntry("../escape.js"), "unsafe entry path"},
		{"absolute", withEntry("/abs.js"), "unsafe entry path"},
		{"Windows drive", withEntry("C:/escape.js"), "unsafe entry path"},
		{"Windows separator", withEntry("assets\\icon.png"), "unsafe entry path"},
		{"Windows device", withEntry("dir/COM1.txt"), "unsafe entry path"},
		{"Windows trailing dot", withEntry("dir/file."), "unsafe entry path"},
		{"duplicate manifest", withEntry("manifest.json"), "duplicate or ambiguous"},
		{"case alias", withEntry("MANIFEST.JSON"), "duplicate or ambiguous"},
		{"file used as directory", withEntry("manifest.json/file"), "duplicate or ambiguous"},
		{"case-alias directory", makeExtension(t, mv3Manifest, zipEntry{name: "A/a.js"}, zipEntry{name: "a/b.js"}), "duplicate or ambiguous"},
		{"symlink", makeExtension(t, mv3Manifest, zipEntry{name: "link", data: []byte("manifest.json"), mode: fs.ModeSymlink | 0o777}), "symbolic link"},
		{"special file", makeExtension(t, mv3Manifest, zipEntry{name: "pipe", mode: fs.ModeNamedPipe}), "special file"},
		{"encrypted", mutate([]byte("PK\x01\x02"), 8, 9), "encrypted or unsupported"},
		{"unsupported method", mutate([]byte("PK\x01\x02"), 10, 99), "encrypted or unsupported"},
		{"local and central disagree", mutate([]byte("PK\x03\x04"), 30, 'M'), "ZIP structure"},
		{"damaged data descriptor", mutate([]byte("PK\x07\x08"), 8, 99), "ZIP structure"},
		{"invalid directory count", mutate([]byte("PK\x05\x06"), 10, 9), "ZIP structure"},
		{"truncated", valid[:len(valid)-1], "ZIP structure"},
		{"extra bytes after ZIP", append(bytes.Clone(valid), 'x'), "ZIP structure"},
		{"ambiguous ZIP end in comment", ambiguousEnd, "ZIP structure"},
		{"nested wrappers", archiveBytes(t, zipEntry{name: "nested.zip", data: archiveBytes(t, zipEntry{name: "child.xpi", data: valid})}), "nested wrappers"},
		{"duplicate extension IDs", archiveBytes(t, zipEntry{name: "one.xpi", data: valid}, zipEntry{name: "two.xpi", data: valid}), "duplicate extension IDs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent := t.TempDir()
			result, err := validate(t.Context(), bytes.NewReader(tt.data), parent, defaultLimits())
			if result != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q error, got %v", tt.want, err)
			}
			assertNoFiles(t, parent)
		})
	}
}

func TestArchiveLimits(t *testing.T) {
	valid := makeExtension(t, mv3Manifest)
	two := archiveBytes(t, zipEntry{name: "one.xpi", data: valid}, zipEntry{name: "two.zip", data: makeExtension(t, mv2Manifest)})
	large := makeExtension(t, mv3Manifest, zipEntry{name: "app.js", data: bytes.Repeat([]byte("x"), 256)})
	bomb := makeExtension(t, mv3Manifest, zipEntry{name: "app.js", data: bytes.Repeat([]byte("x"), (1<<20)+1)})
	bounded := makeExtension(t, mv3Manifest, zipEntry{name: "payload", data: []byte("data")})
	for _, tt := range []struct {
		name string
		data []byte
		set  func(*limits)
		want string
	}{
		{"archive", valid, func(l *limits) { l.archive = int64(len(valid) - 1) }, "compressed size limit"},
		{"entry", large, func(l *limits) { l.entry = 150 }, "decompressed size limit"},
		{"manifest", valid, func(l *limits) { l.manifest = 32 }, "manifest.json"},
		{"total", large, func(l *limits) { l.total = 240 }, "total decompressed size limit"},
		{"aggregate wrapper work", two, func(l *limits) { l.total = int64(len(valid) + len(makeExtension(t, mv2Manifest)) + 10) }, "total decompressed size limit"},
		{"entry count", bounded, func(l *limits) { l.entries = 1 }, "too many ZIP entries"},
		{"package count", two, func(l *limits) { l.packages = 1 }, "too many extension packages"},
		{"compression ratio", bomb, func(*limits) {}, "compression ratio limit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := defaultLimits()
			tt.set(&l)
			_, err := validate(t.Context(), bytes.NewReader(tt.data), t.TempDir(), l)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("wanted %q, got %v", tt.want, err)
			}
		})
	}
}

func TestActualDecompressedSizeAndChecksum(t *testing.T) {
	archive := makeExtension(t, mv3Manifest, zipEntry{name: "payload", data: bytes.Repeat([]byte("a"), 64)})
	t.Run("false declared size", func(t *testing.T) {
		corrupt := bytes.Clone(archive)
		cd := bytes.Index(corrupt, []byte("PK\x01\x02"))
		nameLen := binary.LittleEndian.Uint16(corrupt[cd+28:])
		next := cd + zipDirectoryHeader + int(nameLen)
		binary.LittleEndian.PutUint32(corrupt[next+24:], 5)
		descriptor := bytes.LastIndex(corrupt[:cd], []byte("PK\x07\x08"))
		binary.LittleEndian.PutUint32(corrupt[descriptor+12:], 5)
		_, err := Validate(t.Context(), bytes.NewReader(corrupt))
		if !errors.Is(err, errZIPStructure) {
			t.Fatalf("invalid actual entry size was not rejected: %v", err)
		}
	})
	t.Run("false declared checksum", func(t *testing.T) {
		corrupt := bytes.Clone(archive)
		cd := bytes.Index(corrupt, []byte("PK\x01\x02"))
		binary.LittleEndian.PutUint32(corrupt[cd+16:], 0)
		descriptor := bytes.Index(corrupt[:cd], []byte("PK\x07\x08"))
		binary.LittleEndian.PutUint32(corrupt[descriptor+4:], 0)
		_, err := Validate(t.Context(), bytes.NewReader(corrupt))
		if !errors.Is(err, errZIPStructure) {
			t.Fatalf("invalid actual entry CRC was not rejected: %v", err)
		}
	})
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestCanceledValidationCleansUp(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	parent := t.TempDir()
	input := readFunc(func(p []byte) (int, error) {
		cancel()
		return copy(p, []byte("partial")), nil
	})
	result, err := validate(ctx, input, parent, defaultLimits())
	if result != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	assertNoFiles(t, parent)
}

func TestLocalizationAndIcon(t *testing.T) {
	manifest := `{"manifest_version":3,"name":"__MSG_ExtensionName__","description":"Start: __MSG_description__","author":"__MSG_missing__",
		"version":"1","default_locale":"en-US","icons":{"128":"icons/good.bin","256":"icons/backup.png"},
		"browser_specific_settings":{"gecko":{"id":"@extension-test","update_url":"https://extensions.internal:8443/updates/tool.json?token=private#fragment"},"gecko_android":{"strict_min_version":"128.0"}}}`
	rawIcon := append(pngIcon(t, 128), []byte("discard me")...)
	data := makeExtension(t, manifest,
		zipEntry{name: "_locales/en_US/messages.json", data: []byte(`{"extensionname":{"message":"Local tool"},
			"description":{"message":"<b>$PRODUCT$</b>","placeholders":{"product":{"content":"Plain text"}}}}`)},
		zipEntry{name: "icons/good.bin", data: rawIcon},
		zipEntry{name: "icons/backup.png", data: pngIcon(t, 64)},
	)
	artifact, err := Validate(t.Context(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer artifact.Close()
	pkg := artifact.Packages()[0]
	want := Metadata{
		ID: "@extension-test", Name: "Local tool", Description: "Start: <b>Plain text</b>", Version: "1", ManifestVersion: 3,
		DefaultLocale: "en-US", UpdateURL: "https://extensions.internal:8443/updates/tool.json",
		Android: Compatibility{StrictMinVersion: "128.0"},
	}
	if actual := pkg.Metadata(); !reflect.DeepEqual(actual, want) {
		t.Errorf("metadata = %+v, want %+v", actual, want)
	}
	icon := pkg.Icon()
	if icon == nil || icon.Name() != "icons/good.bin" || icon.Width() != 128 || icon.Height() != 128 ||
		icon.MediaType() != "image/png" {
		t.Fatal("valid raster was not extracted")
	}
	normalized, err := io.ReadAll(icon.Reader())
	if err != nil || bytes.Contains(normalized, []byte("discard me")) {
		t.Fatal("marketplace icon contains trailing input")
	}
	if _, err := png.Decode(bytes.NewReader(normalized)); err != nil {
		t.Fatalf("invalid normalized PNG: %v", err)
	}
}

func TestMissingRequiredTranslation(t *testing.T) {
	manifest := strings.Replace(mv3Manifest, `"name":"Firefox Tool"`, `"name":"__MSG_missing__","default_locale":"en"`, 1)
	raw := makeExtension(t, manifest, zipEntry{name: "_locales/en/messages.json", data: []byte("{}")})
	_, err := Validate(t.Context(), bytes.NewReader(raw))
	if err == nil || !strings.Contains(err.Error(), "translation") {
		t.Fatalf("missing name translation was accepted: %v", err)
	}
}

func TestBadOptionalIconsAreUnavailable(t *testing.T) {
	for _, tt := range []struct {
		name, path string
		data       []byte
	}{
		{"invalid content", "image.png", []byte("<svg>unsafe</svg>")},
		{"too large dimensions", "image.png", pngIcon(t, maxIconDimension+1)},
		{"remote", "https://example.invalid/icon.png", nil},
		{"missing", "missing.png", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manifest := strings.TrimSuffix(mv3Manifest, "}") + fmt.Sprintf(`,"icons":{"128":%q}}`, tt.path)
			var entries []zipEntry
			if tt.data != nil {
				entries = append(entries, zipEntry{name: tt.path, data: tt.data})
			}
			artifact, err := Validate(t.Context(), bytes.NewReader(makeExtension(t, manifest, entries...)))
			if err != nil {
				t.Fatal(err)
			}
			defer artifact.Close()
			if artifact.Packages()[0].Icon() != nil {
				t.Fatal("invalid optional icon was exposed")
			}
		})
	}
}

func pngIcon(t testing.TB, size int) []byte {
	t.Helper()
	pixels := image.NewNRGBA(image.Rect(0, 0, size, size))
	pixels.Set(0, 0, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, pixels); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func assertNoFiles(t testing.TB, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary file cleanup failed: %d entries, %v", len(entries), err)
	}
}

func FuzzValidateArchive(f *testing.F) {
	f.Add(makeExtension(f, mv3Manifest))
	f.Add(archiveBytes(f, zipEntry{name: "test.xpi", data: makeExtension(f, mv2Manifest)}))
	f.Add([]byte("not an archive"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 64<<10 {
			t.Skip()
		}
		l := defaultLimits()
		l.archive, l.entry, l.total = 64<<10, 128<<10, 256<<10
		artifact, err := validate(t.Context(), bytes.NewReader(raw), "", l)
		if err == nil {
			if len(artifact.Packages()) == 0 {
				t.Error("validated artifact has no packages")
			}
			if err := artifact.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}
