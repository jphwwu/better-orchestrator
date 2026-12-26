package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	snapshotIndexName     = "file-index.jsonl"
	snapshotReadBytes     = 8 << 10
	snapshotReadLines     = 120
	snapshotReadLineBytes = 1024
)

const snapshotNavigation = "Read changes.json in pages if needed to see the capture scope and any omissions. " +
	"Search " + snapshotIndexName + " for the literal path, or read the index in pages. " +
	"Each matching row gives a snapshot file and a one-based offset and limit (number of lines). Read those ranges in index order. " +
	"A row with source_line contains quoted fragments of that original line in a .long-lines file. Read every fragment in order, including across rows for the same source_line. " +
	"Rows with an empty path hold patch text without a file header. For older snapshots without the index, read the patches and untracked copies directly in ranges. "

type snapshotReadRange struct {
	File       string `json:"file"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
	SourceLine int    `json:"source_line,omitempty"`
	Path       string `json:"path"`
}

type snapshotIndex struct {
	directory string
	encoder   *json.Encoder
}

// writeFile indexes a patch (empty path) or an untracked copy (its source path).
// The original stays intact. Only lines too wide for a reader are copied into
// a companion file, so a large patch of ordinary lines only adds index rows.
func (index snapshotIndex) writeFile(ctx context.Context, file, content, path string) error {
	if err := os.WriteFile(filepath.Join(index.directory, file), []byte(content), 0600); err != nil {
		return err
	}

	isPatch := path == ""
	ranges := snapshotRangeWriter{encoder: index.encoder}
	var fragments strings.Builder
	fragmentLine := 1
	for lineNumber := 1; content != ""; lineNumber++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, rest, newline := strings.Cut(content, "\n")
		length := len(line)
		if newline {
			length++
		}
		if isPatch {
			path = snapshotPatchPath(line, path, newline)
		}

		if length <= snapshotReadLineBytes {
			if err := ranges.add(file, path, lineNumber, 0, length); err != nil {
				return err
			}
		} else {
			for fragment := range snapshotLineFragments(content[:length]) {
				if err := ranges.add(file+".long-lines", path, fragmentLine, lineNumber, len(fragment)+1); err != nil {
					return err
				}
				fragments.WriteString(fragment)
				fragments.WriteByte('\n')
				fragmentLine++
			}
		}
		content = rest
	}
	if err := ranges.flush(); err != nil {
		return err
	}
	if fragments.Len() > 0 {
		return os.WriteFile(filepath.Join(index.directory, file+".long-lines"), []byte(fragments.String()), 0600)
	}
	return nil
}

func snapshotPatchPath(line, current string, completeLine bool) string {
	if header, ok := strings.CutPrefix(line, "diff --git "); ok {
		if !completeLine {
			return ""
		}
		return diffHeaderPath(header)
	}
	if note, ok := strings.CutPrefix(line, "Submodule "); ok {
		if quoted, ok := strings.CutSuffix(note, " has local changes"); ok {
			name, _ := strconv.Unquote(quoted)
			return name
		}
	}
	return current
}

func snapshotLineFragments(line string) func(func(string) bool) {
	return func(yield func(string) bool) {
		// A quoted byte can take up to four bytes, plus the surrounding quotes.
		const fragmentBytes = (snapshotReadLineBytes - 3) / 4
		for len(line) > fragmentBytes {
			end := fragmentBytes
			for end > fragmentBytes-utf8.UTFMax+1 && !utf8.RuneStart(line[end]) {
				end--
			}
			if !yield(strconv.Quote(line[:end])) {
				return
			}
			line = line[end:]
		}
		yield(strconv.Quote(line))
	}
}

type snapshotRangeWriter struct {
	encoder *json.Encoder
	pending snapshotReadRange
	bytes   int
}

func (writer *snapshotRangeWriter) add(file, path string, offset, sourceLine, length int) error {
	pending := &writer.pending
	if pending.File != file || pending.Path != path || pending.SourceLine != sourceLine ||
		pending.Limit == snapshotReadLines || writer.bytes+length > snapshotReadBytes {
		if err := writer.flush(); err != nil {
			return err
		}
		*pending = snapshotReadRange{File: file, Path: path, Offset: offset, SourceLine: sourceLine}
		writer.bytes = 0
	}
	pending.Limit++
	writer.bytes += length
	return nil
}

func (writer *snapshotRangeWriter) flush() error {
	if writer.pending.Limit == 0 {
		return nil
	}
	return writer.encoder.Encode(writer.pending)
}
