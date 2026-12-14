package xpi

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"slices"
	"strings"
	"unicode"
)

const (
	zipEndHeader        = 22
	zipDirectoryHeader  = 46
	zipLocalHeader      = 30
	maxDirectoryBytes   = 4 << 20
	maxPathBytes        = 1024
	maxPathDepth        = 32
	maxCompressionRatio = 200
)

var (
	errZIPStructure = errors.New("invalid or unsupported ZIP structure")
	errEntryLimit   = errors.New("ZIP entry exceeds its decompressed size limit")
	errTotalLimit   = errors.New("archive exceeds the total decompressed size limit")
)

type archiveBudget struct {
	remaining int64
	entries   int
}

type checkedArchive struct {
	ctx      context.Context
	rules    limits
	budget   *archiveBudget
	entries  []*zip.File
	files    map[string]*zip.File
	verified map[*zip.File]bool
}

func openArchive(ctx context.Context, input io.ReaderAt, size int64, rules limits, budget *archiveBudget) (*checkedArchive, error) {
	input = contextReaderAt{ctx, input}
	directory, offsets, err := checkDirectory(input, size, budget.entries)
	if err != nil {
		return nil, archiveError(ctx, err)
	}
	reader, err := zip.NewReader(input, size)
	if err != nil || len(reader.File) != len(offsets) {
		return nil, archiveError(ctx, errZIPStructure)
	}

	a := &checkedArchive{
		ctx: ctx, rules: rules, budget: budget, entries: reader.File,
		files: make(map[string]*zip.File), verified: make(map[*zip.File]bool),
	}
	paths := make(map[string]archivePath)
	type entryLayout struct {
		header, dataEnd int64
		entry           *zip.File
	}
	layout := make([]entryLayout, 0, len(offsets))
	var total uint64
	for i, entry := range reader.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := checkEntry(entry, rules.entry, size, paths); err != nil {
			return nil, err
		}
		total += entry.UncompressedSize64
		if total > uint64(budget.remaining) {
			return nil, errTotalLimit
		}
		end, err := checkLocalHeader(input, entry, offsets[i], directory)
		if err != nil {
			return nil, archiveError(ctx, err)
		}
		layout = append(layout, entryLayout{offsets[i], end, entry})
		if !entry.Mode().IsDir() {
			a.files[entry.Name] = entry
		}
	}
	budget.entries -= len(offsets)

	slices.SortFunc(layout, func(a, b entryLayout) int {
		return cmp.Compare(a.header, b.header)
	})
	if len(layout) > 0 && layout[0].header != 0 {
		return nil, errZIPStructure
	}
	for i, span := range layout {
		next := directory
		if i+1 < len(layout) {
			next = layout[i+1].header
		}
		if next < span.dataEnd || !validDescriptor(input, span.entry, span.dataEnd, next-span.dataEnd) {
			return nil, archiveError(ctx, errZIPStructure)
		}
	}
	return a, nil
}

// Check the directory boundary and count before archive/zip allocates entry
// records. These limits fit in ordinary ZIP directory fields.
func checkDirectory(input io.ReaderAt, size int64, limit int) (int64, []int64, error) {
	tail := make([]byte, min(size, zipEndHeader+65535))
	if size < zipEndHeader {
		return 0, nil, errZIPStructure
	}
	if _, err := input.ReadAt(tail, size-int64(len(tail))); err != nil {
		return 0, nil, errZIPStructure
	}
	var end []byte
	for i := len(tail) - zipEndHeader; i >= 0; i-- {
		if binary.LittleEndian.Uint32(tail[i:]) == 0x06054b50 {
			// archive/zip also selects the last signature. A marker inside a
			// comment must not make it parse a different directory than ours.
			if int(binary.LittleEndian.Uint16(tail[i+20:])) != len(tail)-i-zipEndHeader {
				return 0, nil, errZIPStructure
			}
			end = tail[i:]
			break
		}
	}
	if end == nil || binary.LittleEndian.Uint32(end[4:]) != 0 {
		return 0, nil, errZIPStructure
	}
	count := int(binary.LittleEndian.Uint16(end[10:]))
	if count == 65535 || int(binary.LittleEndian.Uint16(end[8:])) != count {
		return 0, nil, errZIPStructure
	}
	if count > limit {
		return 0, nil, errors.New("artifact contains too many ZIP entries")
	}
	start := int64(binary.LittleEndian.Uint32(end[16:]))
	length := int64(binary.LittleEndian.Uint32(end[12:]))
	endOffset := size - int64(len(end))
	if length > maxDirectoryBytes || start+length != endOffset {
		return 0, nil, errZIPStructure
	}
	if length == 0xffff && endOffset >= 20 {
		// archive/zip checks for a ZIP64 locator for this directory length.
		var locator [4]byte
		if _, err := input.ReadAt(locator[:], endOffset-20); err != nil ||
			binary.LittleEndian.Uint32(locator[:]) == 0x07064b50 {
			return 0, nil, errZIPStructure
		}
	}
	offsets := make([]int64, 0, count)
	position := start
	var header [zipDirectoryHeader]byte
	for range count {
		if position+zipDirectoryHeader > endOffset {
			return 0, nil, errZIPStructure
		}
		if _, err := input.ReadAt(header[:], position); err != nil ||
			binary.LittleEndian.Uint32(header[:]) != 0x02014b50 || binary.LittleEndian.Uint16(header[34:]) != 0 {
			return 0, nil, errZIPStructure
		}
		nameBytes := int64(binary.LittleEndian.Uint16(header[28:]))
		if nameBytes == 0 || nameBytes > maxPathBytes {
			return 0, nil, errors.New("ZIP contains an unsafe entry path")
		}
		position += zipDirectoryHeader + nameBytes + int64(binary.LittleEndian.Uint16(header[30:])) +
			int64(binary.LittleEndian.Uint16(header[32:]))
		offsets = append(offsets, int64(binary.LittleEndian.Uint32(header[42:])))
	}
	if position != endOffset {
		return 0, nil, errZIPStructure
	}
	return start, offsets, nil
}

func checkEntry(entry *zip.File, entryLimit, size int64, paths map[string]archivePath) error {
	if entry.Flags & ^uint16(0x080e) != 0 ||
		(entry.Method != zip.Store && entry.Method != zip.Deflate) {
		return errors.New("ZIP contains an encrypted or unsupported entry")
	}
	directory := strings.HasSuffix(entry.Name, "/")
	unixType := entry.ExternalAttrs >> 16 & 0170000
	if (!entry.Mode().IsRegular() && !entry.Mode().IsDir()) ||
		(unixType != 0 && unixType != 0100000 && unixType != 0040000) {
		return errors.New("ZIP contains a symbolic link or special file")
	}
	if directory != entry.Mode().IsDir() || (directory && unixType == 0100000) ||
		(!directory && unixType == 0040000) || (directory && entry.UncompressedSize64 != 0) {
		return errZIPStructure
	}
	name := strings.TrimSuffix(entry.Name, "/")
	if !safeArchivePath(name) {
		return errors.New("ZIP contains an unsafe entry path")
	}
	if err := indexArchivePath(paths, name, directory); err != nil {
		return err
	}
	if entry.CompressedSize64 > uint64(size) ||
		(entry.Method == zip.Store && entry.CompressedSize64 != entry.UncompressedSize64) {
		return errZIPStructure
	}
	if entry.UncompressedSize64 > uint64(entryLimit) {
		return errEntryLimit
	}
	if entry.UncompressedSize64 > 1<<20 && entry.UncompressedSize64 > maxCompressionRatio*entry.CompressedSize64 {
		return errors.New("ZIP entry exceeds the compression ratio limit")
	}
	if !safeExtra(entry.Extra) {
		return errZIPStructure
	}
	return nil
}

func checkLocalHeader(input io.ReaderAt, entry *zip.File, offset, directory int64) (int64, error) {
	var header [zipLocalHeader]byte
	if offset+zipLocalHeader > directory {
		return 0, errZIPStructure
	}
	if _, err := input.ReadAt(header[:], offset); err != nil ||
		binary.LittleEndian.Uint32(header[:]) != 0x04034b50 ||
		binary.LittleEndian.Uint16(header[6:]) != entry.Flags ||
		binary.LittleEndian.Uint16(header[8:]) != entry.Method {
		return 0, errZIPStructure
	}
	nameBytes := int(binary.LittleEndian.Uint16(header[26:]))
	extraBytes := int(binary.LittleEndian.Uint16(header[28:]))
	body := offset + zipLocalHeader + int64(nameBytes+extraBytes)
	end := body + int64(entry.CompressedSize64)
	if nameBytes != len(entry.Name) || end > directory {
		return 0, errZIPStructure
	}
	fields := make([]byte, nameBytes+extraBytes)
	if _, err := input.ReadAt(fields, offset+zipLocalHeader); err != nil ||
		string(fields[:nameBytes]) != entry.Name || !safeExtra(fields[nameBytes:]) {
		return 0, errZIPStructure
	}
	actualOffset, err := entry.DataOffset()
	if err != nil || actualOffset != body {
		return 0, errZIPStructure
	}
	crc := binary.LittleEndian.Uint32(header[14:])
	compressed, expanded, ok := localSizes(header[18:26], fields[nameBytes:])
	if !ok {
		return 0, errZIPStructure
	}
	descriptor := entry.Flags&8 != 0
	if (crc != 0 || !descriptor) && crc != entry.CRC32 ||
		(compressed != 0 || !descriptor) && compressed != entry.CompressedSize64 ||
		(expanded != 0 || !descriptor) && expanded != entry.UncompressedSize64 {
		return 0, errZIPStructure
	}
	return end, nil
}

func localSizes(header, extra []byte) (compressed, expanded uint64, ok bool) {
	compressed = uint64(binary.LittleEndian.Uint32(header))
	expanded = uint64(binary.LittleEndian.Uint32(header[4:]))
	const zip64 = 0xffffffff
	if compressed != zip64 && expanded != zip64 {
		return compressed, expanded, true
	}
	// Some writers reserve ZIP64 local size fields even though the final
	// directory and the actual entry sizes fit the ordinary ZIP limits.
	for len(extra) > 0 {
		size := int(binary.LittleEndian.Uint16(extra[2:]))
		if binary.LittleEndian.Uint16(extra) != 1 {
			extra = extra[4+size:]
			continue
		}
		values := extra[4 : 4+size]
		if expanded == zip64 {
			if len(values) < 8 {
				return 0, 0, false
			}
			expanded, values = binary.LittleEndian.Uint64(values), values[8:]
		}
		if compressed == zip64 {
			if len(values) < 8 {
				return 0, 0, false
			}
			compressed = binary.LittleEndian.Uint64(values)
		}
		return compressed, expanded, true
	}
	return 0, 0, false
}

// Some writers use an optional signature or 64-bit sizes in descriptors even
// for small streamed ZIPs. Validate both layouts against the directory.
func validDescriptor(input io.ReaderAt, entry *zip.File, start, length int64) bool {
	if entry.Flags&8 == 0 {
		return length == 0
	}
	var buf [24]byte
	if length != 12 && length != 16 && length != 20 && length != 24 {
		return false
	}
	fields := buf[:length]
	if _, err := input.ReadAt(fields, start); err != nil {
		return false
	}
	if length == 16 || length == 24 {
		if binary.LittleEndian.Uint32(fields) != 0x08074b50 {
			return false
		}
		fields = fields[4:]
	}
	if binary.LittleEndian.Uint32(fields) != entry.CRC32 {
		return false
	}
	if len(fields) == 12 {
		return uint64(binary.LittleEndian.Uint32(fields[4:])) == entry.CompressedSize64 &&
			uint64(binary.LittleEndian.Uint32(fields[8:])) == entry.UncompressedSize64
	}
	return binary.LittleEndian.Uint64(fields[4:]) == entry.CompressedSize64 &&
		binary.LittleEndian.Uint64(fields[12:]) == entry.UncompressedSize64
}

func safeExtra(extra []byte) bool {
	seenZIP64 := false
	for len(extra) > 0 {
		if len(extra) < 4 {
			return false
		}
		key := binary.LittleEndian.Uint16(extra)
		size := int(binary.LittleEndian.Uint16(extra[2:]))
		// An alternate Unicode pathname or an AES record changes how other
		// ZIP readers might interpret the entry.
		if key == 0x7075 || key == 0x9901 || size > len(extra)-4 {
			return false
		}
		if key == 1 {
			if seenZIP64 {
				return false
			}
			seenZIP64 = true
		}
		extra = extra[4+size:]
	}
	return true
}

func (a *checkedArchive) consume(entry *zip.File, maximum int64, use func(io.Reader) error) error {
	if entry.UncompressedSize64 > uint64(maximum) {
		return errEntryLimit
	}
	if entry.UncompressedSize64 > uint64(a.budget.remaining) {
		return errTotalLimit
	}
	raw, err := entry.OpenRaw()
	if err != nil {
		return archiveError(a.ctx, errZIPStructure)
	}
	compressed := bufio.NewReader(raw)
	var src io.Reader = compressed
	if entry.Method == zip.Deflate {
		// A ByteReader leaves any bytes after the deflate stream in the buffer.
		inflated := flate.NewReader(compressed)
		defer inflated.Close()
		src = inflated
	}

	hash := crc32.NewIEEE()
	limit := min(maximum, a.budget.remaining, int64(entry.UncompressedSize64))
	bounded := &io.LimitedReader{R: contextReader{a.ctx, src}, N: limit + 1}
	err = use(io.TeeReader(bounded, hash))
	read := limit + 1 - bounded.N
	if read > maximum {
		return errEntryLimit
	}
	if read > a.budget.remaining {
		return errTotalLimit
	}
	if err != nil {
		return archiveError(a.ctx, err)
	}
	if uint64(read) != entry.UncompressedSize64 || hash.Sum32() != entry.CRC32 {
		return errZIPStructure
	}
	if _, err := compressed.Peek(1); err != io.EOF {
		return archiveError(a.ctx, errZIPStructure)
	}
	a.budget.remaining -= read
	a.verified[entry] = true
	return nil
}

func (a *checkedArchive) readSmall(entry *zip.File, limit int64) ([]byte, error) {
	var buffer bytes.Buffer
	err := a.consume(entry, limit, func(input io.Reader) error {
		_, err := io.Copy(&buffer, input)
		return err
	})
	return buffer.Bytes(), err
}

func archiveError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, zip.ErrChecksum), errors.Is(err, zip.ErrFormat),
		errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return errZIPStructure
	}
	var corrupt flate.CorruptInputError
	var pathError *fs.PathError
	if errors.As(err, &corrupt) || errors.As(err, &pathError) {
		return errZIPStructure
	}
	return err
}

func safeArchivePath(name string) bool {
	if name == "." || len(name) > maxPathBytes || !fs.ValidPath(name) ||
		strings.Count(name, "/") >= maxPathDepth ||
		strings.ContainsAny(name, "\\:<>\"|?*") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for segment := range strings.SplitSeq(name, "/") {
		base, _, _ := strings.Cut(segment, ".")
		base = strings.ToUpper(strings.TrimRight(base, " "))
		if strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " ") ||
			base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" ||
			base == "CONIN$" || base == "CONOUT$" {
			return false
		}
		if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
			switch base[3:] {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return false
			}
		}
	}
	return true
}

type archivePath struct {
	spelling  string
	directory bool
	explicit  bool
}

func indexArchivePath(paths map[string]archivePath, name string, directory bool) error {
	folded := foldPath(name)
	for originalStart, foldedStart := 0, 0; ; {
		next := strings.IndexByte(name[originalStart:], '/')
		explicit := next < 0
		originalEnd, foldedEnd := len(name), len(folded)
		if !explicit {
			originalEnd = originalStart + next
			foldedEnd = foldedStart + strings.IndexByte(folded[foldedStart:], '/')
		}
		key, spelling := folded[:foldedEnd], name[:originalEnd]
		isDir := directory || !explicit
		prior, exists := paths[key]
		if exists && (prior.spelling != spelling || prior.directory != isDir || (explicit && prior.explicit)) {
			return errors.New("ZIP contains duplicate or ambiguous entry paths")
		}
		paths[key] = archivePath{spelling, isDir, explicit || prior.explicit}
		if explicit {
			return nil
		}
		originalStart, foldedStart = originalEnd+1, foldedEnd+1
	}
}

func foldPath(name string) string {
	return strings.Map(func(r rune) rune {
		folded := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			folded = min(folded, next)
		}
		return folded
	}, name)
}
