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
	list, err := reviewGit(ctx, path, env, changeDiffArgs(comparison, "--raw", "--no-abbrev", "-z")...)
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

	excluded, err := capture.excludedFromPatch(ctx, path, env, entries)
	if err != nil || len(excluded) == len(changes.Files) {
		return err
	}

	patch := capture.patch()
	if err := changes.readPatch(ctx, path, env, comparison, patch, excluded...); err != nil {
		return err
	}

	capture.bytes += patch.size
	switch {
	case changes.Truncated || !utf8.ValidString(changes.Patch) || strings.ContainsRune(changes.Patch, 0):
		capture.incomplete(errors.New("The captured patch is truncated or contains text that cannot be represented in the review."))
	case strings.Contains(changes.Patch, "\nBinary files "):
		capture.incomplete(errors.New("Git omitted content that may be text."))
	}

	return nil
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
			continue
		}

		entries = append(entries, reviewDiffEntry{name: name, modes: [2]string{fields[0], fields[1]}, objects: [2]string{fields[2], fields[3]}})
	}

	return entries, nil
}

func (capture *reviewCapture) excludedFromPatch(ctx context.Context, path string, env []string, entries []reviewDiffEntry) ([]string, error) {
	var objects []string
	seen := make(map[string]bool)
	for _, entry := range entries {
		for _, object := range entry.objects {
			if !zeroObjectID(object) && !seen[object] {
				objects = append(objects, object)
				seen[object] = true
			}
		}
	}

	blobs, err := readReviewBlobs(ctx, path, env, objects)
	if err != nil {
		return nil, err
	}

	var excluded []string
	for _, entry := range entries {
		if capture.omitsDiff(ctx, path, entry, blobs) {
			excluded = append(excluded, excludeReviewPath(entry.name))
		}
	}

	return excluded, nil
}

var reviewPathEscapes = strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[")

func excludeReviewPath(name string) string {
	pattern := reviewPathEscapes.Replace(name)
	if !strings.HasPrefix(pattern, "\\") {
		// Force Git to match the file name as a glob, without matching its descendants.
		pattern = "\\" + pattern
	}

	return ":(top,glob,exclude)" + pattern
}

func (capture *reviewCapture) omitsDiff(ctx context.Context, path string, entry reviewDiffEntry, blobs map[string]reviewContent) bool {
	var binary, text, unavailable bool
	for side, object := range entry.objects {
		if entry.modes[side] == "000000" {
			continue
		}

		content := blobs[object]
		if zeroObjectID(object) {
			content = reviewWorktreeContent(ctx, path, entry.name)
		}
		if content.err != nil {
			capture.incomplete(fmt.Errorf("incomplete capture of %q: %w", entry.name, content.err))
			unavailable = true
			continue
		}

		if content.kind == "" || entry.modes[side] == "120000" {
			text = text || content.size > 0
			continue
		}

		binary = true
		if !utf8.ValidString(entry.name) {
			capture.incomplete(fmt.Errorf("binary file name %q cannot be represented in the review", entry.name))
			continue
		}
		capture.binaries[entry.name] = binaryFileMetadata(entry.name, content.kind, content.size)
	}

	if binary && text {
		capture.incomplete(fmt.Errorf("incomplete capture of %q: the change mixes text and binary content", entry.name))
	}

	return binary || unavailable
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
	root, err := os.OpenRoot(path)
	if err != nil {
		return reviewContent{err: err}
	}
	defer root.Close()

	info, err := root.Lstat(name)
	if err != nil {
		return reviewContent{err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return reviewContent{size: info.Size()}
	}
	if !info.Mode().IsRegular() {
		return reviewContent{err: errors.New("not a regular source file")}
	}

	file, err := openRevisionFile(root, name, info)
	if err != nil {
		return reviewContent{err: err}
	}
	defer file.Close()

	return probeReviewContent(revisionReader{ctx, file}, info.Size())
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
	case !bytes.ContainsRune(prefix, 0), bytes.HasPrefix(prefix, []byte("\xef\xbb\xbf")):
		return "", nil
	}

	// Media signatures alone can match source text, such as a line starting with BM.
	kind, _, _ := strings.Cut(http.DetectContentType(prefix), ";")
	if strings.HasPrefix(kind, "text/") {
		return unknownBinaryType, nil
	}

	return kind, nil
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
