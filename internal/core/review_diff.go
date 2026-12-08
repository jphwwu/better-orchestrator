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
	list, err := reviewGit(ctx, path, env, changeDiffArgs(comparison, "--raw", "--numstat", "--no-abbrev", "-z")...)
	if err != nil {
		return err
	}

	records := splitGitRecords(list, "\x00")
	entries := make(map[string][]string)
	for len(records) > 0 && strings.HasPrefix(records[0], ":") {
		fields := strings.Fields(strings.TrimPrefix(records[0], ":"))
		if len(fields) != 5 || len(records) < 2 {
			return errors.New("unexpected Git raw diff record")
		}

		name := records[1]
		entries[name] = fields
		changes.Files = append(changes.Files, name)
		capture.submodules = capture.submodules || fields[0] == "160000" || fields[1] == "160000"
		records = records[2:]
	}

	if len(changes.Files) == 0 {
		return nil
	}

	patch := capture.patch()
	if err := changes.readPatch(ctx, path, env, comparison, patch); err != nil {
		return err
	}

	capture.bytes += patch.size
	if changes.Truncated || !utf8.ValidString(changes.Patch) || strings.ContainsRune(changes.Patch, 0) {
		capture.incomplete(errors.New("The captured patch is truncated or contains text that cannot be represented in the review."))
	}

	if capture.bytes <= reviewBudgetBytes {
		capture.inspectBinaryDiffs(ctx, path, env, records, entries)
	}

	return nil
}

func (capture *reviewCapture) inspectBinaryDiffs(ctx context.Context, path string, env, records []string, entries map[string][]string) {
	for _, record := range records {
		name, binary := strings.CutPrefix(record, "-\t-\t")
		if !binary {
			continue
		}

		fields := entries[name]
		if len(fields) != 5 {
			capture.incomplete(errors.New("Git did not identify a binary diff path."))
			continue
		}
		if fields[0] == "160000" || fields[1] == "160000" {
			continue
		}

		if err := capture.inspectBinaryDiff(ctx, path, env, name, fields); err != nil {
			capture.incomplete(fmt.Errorf("incomplete capture of %q: %w", name, err))
		}
	}
}

func (capture *reviewCapture) inspectBinaryDiff(ctx context.Context, path string, env []string, name string, fields []string) error {
	if !utf8.ValidString(name) {
		return errors.New("file name cannot be represented in the review")
	}

	omittedText := false
	for side := range 2 {
		mode, object := fields[side], fields[side+2]
		if mode == "000000" {
			continue
		}
		if side == 1 && object == fields[2] {
			continue
		}

		var binary ReviewBinaryFile
		var err error
		if strings.TrimLeft(object, "0") == "" {
			binary, err = reviewWorktreeBinary(ctx, path, name)
		} else {
			binary, err = reviewBlobBinary(ctx, path, env, name, object)
		}
		if err != nil {
			return err
		}

		if binary.Type != "" {
			capture.binaries[name] = binary
		} else if binary.SizeBytes > 0 {
			omittedText = true
		}
	}

	if omittedText {
		return errors.New("Git omitted content that may be text")
	}

	return nil
}

func reviewWorktreeBinary(ctx context.Context, path, name string) (ReviewBinaryFile, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return ReviewBinaryFile{}, err
	}
	defer root.Close()

	info, err := root.Lstat(name)
	if err != nil {
		return ReviewBinaryFile{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ReviewBinaryFile{Path: name, SizeBytes: info.Size()}, nil
	}
	if !info.Mode().IsRegular() {
		return ReviewBinaryFile{}, errors.New("not a regular source file")
	}

	file, err := openRevisionFile(root, name, info)
	if err != nil {
		return ReviewBinaryFile{}, err
	}
	defer file.Close()

	return probeReviewBinary(revisionReader{ctx, file}, name, info.Size())
}

func reviewBlobBinary(ctx context.Context, path string, env []string, name, object string) (ReviewBinaryFile, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	command := reviewGitCommand(ctx, path, env, "cat-file", "--batch")
	command.Stdin = strings.NewReader(object + "\n")
	stdout, err := command.StdoutPipe()
	if err != nil {
		return ReviewBinaryFile{}, err
	}
	if err := command.Start(); err != nil {
		return ReviewBinaryFile{}, err
	}
	defer func() {
		// Only the header and a short prefix are needed, even for large blobs.
		cancel()
		_ = command.Wait()
	}()

	reader := bufio.NewReader(stdout)
	header, err := reader.ReadString('\n')
	if err != nil {
		return ReviewBinaryFile{}, err
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[0] != object || fields[1] != "blob" {
		return ReviewBinaryFile{}, errors.New("Git did not return the expected blob")
	}

	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return ReviewBinaryFile{}, errors.New("invalid Git blob size")
	}

	return probeReviewBinary(reader, name, size)
}

func probeReviewBinary(src io.Reader, name string, size int64) (ReviewBinaryFile, error) {
	prefix := make([]byte, min(binaryProbeBytes, size))
	if _, err := io.ReadFull(src, prefix); err != nil {
		return ReviewBinaryFile{}, err
	}

	return ReviewBinaryFile{Path: name, SizeBytes: size, Type: reviewBinaryType(name, prefix)}, nil
}

func reviewBinaryType(name string, prefix []byte) string {
	const generic = "application/octet-stream"
	kind, _, _ := strings.Cut(http.DetectContentType(prefix), ";")
	if kind != generic && !strings.HasPrefix(kind, "text/") {
		return kind
	}
	if !bytes.ContainsRune(prefix, 0) {
		return ""
	}

	kind, _, _ = strings.Cut(mime.TypeByExtension(filepath.Ext(name)), ";")
	if kind == "" || strings.HasPrefix(kind, "text/") {
		return generic
	}

	return kind
}
