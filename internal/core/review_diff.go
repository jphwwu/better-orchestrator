package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const reviewBudgetBytes = 8 << 20
const binaryProbeBytes = 8000 // Git's NUL-byte probe window.
const unknownBinaryType = "application/octet-stream"

type ReviewBinaryFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Type      string `json:"type"`
}

func (file ReviewBinaryFile) Report() string {
	return "Binary file not read · " + strconv.Quote(file.Path)
}

type reviewCapture struct {
	bytes      int64
	binaries   map[string]ReviewBinaryFile
	submodules bool
	partial    error
	// pathspecs narrow every diff and the untracked file list.
	pathspecs []string
	// untrackedSizes records the bytes each untracked file adds to the budget.
	untrackedSizes map[string]int64
}

func (capture *reviewCapture) patch() *limitedPatch {
	return &limitedPatch{limit: max(0, reviewBudgetBytes-capture.bytes)}
}

func (capture *reviewCapture) incomplete(err error) {
	if capture.partial == nil {
		capture.partial = err
	}
}

func (capture *reviewCapture) inspectDiff(ctx context.Context, path string, env, comparison []string, changes *ChangeSet) error {
	list, err := reviewGit(ctx, path, env, append(changeDiffArgs(comparison, "--raw", "--no-abbrev", "-z"), capture.pathspecs...)...)
	if err != nil {
		return err
	}

	records := splitGitRecords(list, "\x00")
	if len(records) == 0 {
		return nil
	}
	entries, err := capture.diffEntries(records, changes)
	if err != nil {
		return err
	}

	textPaths, textSides, err := capture.classifyDiff(ctx, path, env, entries)
	if err != nil {
		return err
	}

	patch := capture.patch()
	if err := writeReviewGitPatches(ctx, path, env, comparison, patch, textPaths, len(entries), capture.pathspecs); err != nil {
		return err
	}
	for _, side := range textSides {
		if err := side.writePatch(ctx, path, env, patch); err != nil {
			capture.incomplete(fmt.Errorf("incomplete capture of %q: %w", side.name, err))
		}
	}

	changes.Patch = patch.text.String()
	changes.Truncated = patch.truncated()
	capture.bytes += patch.size
	switch {
	case changes.Truncated || !utf8.ValidString(changes.Patch) || strings.ContainsRune(changes.Patch, 0):
		capture.incomplete(errors.New("The captured patch is truncated or contains text that cannot be represented in the review."))
	case strings.Contains(changes.Patch, "\nBinary files "):
		capture.incomplete(errors.New("Git omitted content that may be text."))
	}

	return nil
}

func writeReviewGitPatches(ctx context.Context, path string, env, comparison []string, patch *limitedPatch, textPaths []string, totalPaths int, filter []string) error {
	write := func(paths []string) error {
		return writeGitPatch(ctx, path, env, reviewPatchArgs(comparison, paths), patch)
	}
	if len(textPaths) == totalPaths {
		return write(filter)
	}

	// Leave room for Git's fixed arguments, the environment and argv pointers.
	const maxPathspecBytes = 32 << 10
	var batch []string
	batchBytes := 0
	for _, name := range textPaths {
		pathspec := reviewPathspec(name)
		argumentBytes := len(pathspec) + 1
		if batchBytes+argumentBytes > maxPathspecBytes && len(batch) > 0 {
			if err := write(batch); err != nil {
				return err
			}
			batch = batch[:0]
			batchBytes = 0
		}
		batch = append(batch, pathspec)
		batchBytes += argumentBytes
	}

	if len(batch) == 0 {
		return nil
	}

	return write(batch)
}

func reviewPatchArgs(comparison, pathspecs []string) []string {
	// Fix the prefixes and hunk markers so the index can identify file headers
	// independently of the checkout's diff configuration.
	return append(changeDiffArgs(comparison, "--patch", "--src-prefix=a/", "--dst-prefix=b/",
		"--output-indicator-old=-", "--output-indicator-new=+", "--output-indicator-context= "), pathspecs...)
}

type reviewDiffEntry struct {
	name    string
	modes   [2]string
	objects [2]string
}

func (capture *reviewCapture) diffEntries(records []string, changes *ChangeSet) ([]reviewDiffEntry, error) {
	var entries []reviewDiffEntry
	for len(records) > 0 {
		raw, ok := strings.CutPrefix(records[0], ":")
		fields := strings.Fields(raw)
		if !ok || len(fields) != 5 || len(records) < 2 {
			return nil, errors.New("unexpected Git raw diff record")
		}

		name := records[1]
		records = records[2:]
		changes.Files = append(changes.Files, name)
		if fields[0] == "160000" || fields[1] == "160000" {
			capture.submodules = true
		}

		entries = append(entries, reviewDiffEntry{name: name, modes: [2]string{fields[0], fields[1]}, objects: [2]string{fields[2], fields[3]}})
	}

	return entries, nil
}

func (capture *reviewCapture) classifyDiff(ctx context.Context, path string, env []string, entries []reviewDiffEntry) ([]string, []reviewTextSide, error) {
	var objects []string
	seen := make(map[string]bool)
	for _, entry := range entries {
		for side, object := range entry.objects {
			if entry.modes[side] != "160000" && !zeroObjectID(object) && !seen[object] {
				objects = append(objects, object)
				seen[object] = true
			}
		}
	}

	blobs, err := readReviewBlobs(ctx, path, env, objects)
	if err != nil {
		return nil, nil, err
	}

	var textPaths []string
	var textSides []reviewTextSide
	for _, entry := range entries {
		omitted, text := capture.classifyDiffEntry(ctx, path, entry, blobs)
		if !omitted {
			textPaths = append(textPaths, entry.name)
		} else if text.name != "" {
			textSides = append(textSides, text)
		}
	}

	return textPaths, textSides, nil
}

var reviewPathEscapes = strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[")

func reviewPathspec(name string) string {
	pattern := reviewPathEscapes.Replace(name)
	if !strings.HasPrefix(pattern, "\\") {
		// Force Git to match the file name as a glob, without matching its descendants.
		pattern = "\\" + pattern
	}

	return ":(top,glob)" + pattern
}

func (capture *reviewCapture) classifyDiffEntry(ctx context.Context, path string, entry reviewDiffEntry, blobs map[string]reviewContent) (bool, reviewTextSide) {
	var omitted bool
	var text reviewTextSide
	for side, object := range entry.objects {
		mode := entry.modes[side]
		if mode == "000000" || mode == "160000" {
			continue
		}

		content := blobs[object]
		if zeroObjectID(object) {
			content = reviewWorktreeContent(ctx, path, entry.name)
		}
		if content.err != nil {
			capture.incomplete(fmt.Errorf("incomplete capture of %q: %w", entry.name, content.err))
			omitted = true
			continue
		}

		if content.kind == "" || mode == "120000" {
			text = reviewTextSide{name: entry.name, mode: mode, object: object, before: side == 0}
			continue
		}

		omitted = true
		if !utf8.ValidString(entry.name) {
			capture.incomplete(fmt.Errorf("binary file name %q cannot be represented in the review", entry.name))
			continue
		}
		capture.binaries[entry.name] = binaryFileMetadata(entry.name, content.kind, content.size)
	}

	return omitted, text
}

func zeroObjectID(object string) bool {
	return strings.TrimLeft(object, "0") == ""
}

type reviewContent struct {
	size int64
	kind string
	err  error
}

func reviewWorktreeContent(ctx context.Context, path, name string) reviewContent {
	file, size, symlink, err := openReviewWorktreeContent(path, name)
	if err != nil {
		return reviewContent{err: err}
	}
	defer file.Close()

	if symlink {
		return reviewContent{size: size}
	}

	return probeReviewContent(revisionReader{ctx, file}, size)
}

func openReviewWorktreeContent(path, name string) (file io.ReadCloser, size int64, symlink bool, err error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer root.Close()

	info, err := root.Lstat(name)
	if err != nil {
		return nil, 0, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(name)
		if err != nil {
			return nil, 0, true, err
		}

		return io.NopCloser(strings.NewReader(target)), int64(len(target)), true, nil
	}
	if !info.Mode().IsRegular() {
		return nil, 0, false, errors.New("not a regular source file")
	}

	regular, err := openRevisionFile(root, name, info)
	if err != nil {
		return nil, 0, false, err
	}

	return regular, info.Size(), false, nil
}

func readReviewBlobs(ctx context.Context, path string, env, objects []string) (map[string]reviewContent, error) {
	if len(objects) == 0 {
		return nil, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	command := reviewGitCommand(ctx, path, env, "cat-file", "--batch")
	command.Stdin = strings.NewReader(strings.Join(objects, "\n") + "\n")
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}

	blobs, readErr := readReviewBlobBatch(bufio.NewReader(stdout), objects)
	if readErr != nil {
		cancel()
	}
	waitErr := command.Wait()

	return blobs, errors.Join(readErr, waitErr)
}

func readReviewBlobBatch(reader *bufio.Reader, objects []string) (map[string]reviewContent, error) {
	blobs := make(map[string]reviewContent, len(objects))
	for _, object := range objects {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != object || fields[1] != "blob" {
			return nil, errors.New("Git did not return the expected blob")
		}

		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return nil, errors.New("invalid Git blob size")
		}

		blobs[object] = probeReviewContent(reader, size)
		// Consume the rest of the blob before reading the next header.
		if _, err := io.CopyN(io.Discard, reader, size-min(size, binaryProbeBytes)); err != nil {
			return nil, err
		}
		if end, err := reader.ReadByte(); err != nil || end != '\n' {
			return nil, errors.New("missing Git blob terminator")
		}
	}

	return blobs, nil
}

func probeReviewContent(src io.Reader, size int64) reviewContent {
	prefix := make([]byte, min(binaryProbeBytes, size))
	if _, err := io.ReadFull(src, prefix); err != nil {
		return reviewContent{err: err}
	}

	kind, err := reviewBinaryType(prefix)
	return reviewContent{size: size, kind: kind, err: err}
}

func reviewBinaryType(prefix []byte) (string, error) {
	switch {
	case bytes.HasPrefix(prefix, []byte("\xff\xfe\x00\x00")), bytes.HasPrefix(prefix, []byte("\x00\x00\xfe\xff")):
		return "", errors.New("UTF-32 text cannot be represented in the review")
	case bytes.HasPrefix(prefix, []byte("\xff\xfe")), bytes.HasPrefix(prefix, []byte("\xfe\xff")):
		return "", errors.New("UTF-16 text cannot be represented in the review")
	case bytes.HasPrefix(prefix, []byte("\xef\xbb\xbf")):
		return "", nil
	case !bytes.ContainsRune(prefix, 0):
		// Git treats a NUL-free prefix as text, so the patch carries the file. A
		// signature that no text file has takes it out of the patch and lists it.
		return unambiguousBinaryType(prefix), nil
	}
	if looksLikeBOMlessUnicode(prefix) {
		return "", errors.New("possible UTF-16 or UTF-32 text cannot be represented in the review")
	}

	// Media signatures alone can match source text, such as a line starting with BM.
	kind, _, _ := strings.Cut(http.DetectContentType(prefix), ";")
	if strings.HasPrefix(kind, "text/") {
		return unknownBinaryType, nil
	}

	return kind, nil
}

var unambiguousSignatures = []struct{ prefix, kind string }{
	{"\x89PNG\r\n\x1a\n", "image/png"},
	{"\xff\xd8\xff", "image/jpeg"},
	{"\x1f\x8b\x08", "application/x-gzip"},
	{"PK\x03\x04", "application/zip"},
	{"PK\x05\x06", "application/zip"},
}

// unambiguousBinaryType names a NUL-free prefix that starts with a signature
// text does not have: control or invalid UTF-8 bytes in the signature itself,
// or a header that also carries binary data. A signature made of printable
// characters alone, such as "%PDF-" or "GIF89a", does not qualify.
func unambiguousBinaryType(prefix []byte) string {
	for _, signature := range unambiguousSignatures {
		if bytes.HasPrefix(prefix, []byte(signature.prefix)) {
			return signature.kind
		}
	}
	if hasPDFBinaryComment(prefix) {
		return "application/pdf"
	}
	if hasBinaryGIFHeader(prefix) {
		return "image/gif"
	}

	return ""
}

// hasPDFBinaryComment matches "%PDF-1.x", then the comment line of at least
// four bytes above 0x7f that the PDF specification recommends for binary files.
func hasPDFBinaryComment(prefix []byte) bool {
	rest, ok := bytes.CutPrefix(prefix, []byte("%PDF-"))
	if !ok || len(rest) < 3 || !isDigit(rest[0]) || rest[1] != '.' || !isDigit(rest[2]) {
		return false
	}

	end := bytes.IndexAny(rest, "\r\n")
	if end < 0 {
		return false
	}
	rest, ok = bytes.CutPrefix(bytes.TrimLeft(rest[end:], "\r\n"), []byte("%"))
	if !ok {
		return false
	}

	high := 0
	for high < len(rest) && rest[high] >= 0x80 {
		high++
	}

	// Valid UTF-8 such as "%äöüß" is text. The convention is raw high bytes.
	return high >= 4 && !validUTF8Prefix(rest[:high])
}

// hasBinaryGIFHeader matches "GIF87a" or "GIF89a" followed by width and height
// bytes that cannot be text.
func hasBinaryGIFHeader(prefix []byte) bool {
	rest, ok := bytes.CutPrefix(prefix, []byte("GIF8"))
	if !ok || len(rest) < 6 || (rest[0] != '7' && rest[0] != '9') || rest[1] != 'a' {
		return false
	}

	// Tab, line feed and carriage return occur in text; other control bytes and
	// bytes that are not UTF-8 do not.
	dimensions := rest[2:6]
	for _, b := range dimensions {
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r') || b == 0x7f {
			return true
		}
	}

	return !validUTF8Prefix(dimensions)
}

// validUTF8Prefix reports whether data is UTF-8 that may end inside a character,
// as when a probe cuts the file.
func validUTF8Prefix(data []byte) bool {
	for cut := 0; cut < utf8.UTFMax && cut < len(data); cut++ {
		tail := data[len(data)-cut:]
		if cut > 0 && (utf8.FullRune(tail) || !utf8.RuneStart(tail[0])) {
			continue
		}
		if utf8.Valid(data[:len(data)-cut]) {
			return true
		}
	}

	return false
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func binaryFileMetadata(name, kind string, size int64) ReviewBinaryFile {
	if kind == unknownBinaryType {
		extensionType, _, _ := strings.Cut(mime.TypeByExtension(filepath.Ext(name)), ";")
		if extensionType != "" && !strings.HasPrefix(extensionType, "text/") {
			kind = extensionType
		}
	}

	return ReviewBinaryFile{Path: name, SizeBytes: size, Type: kind}
}
