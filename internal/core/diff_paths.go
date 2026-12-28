package core

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
)

// validateDiffPaths refuses a path filter without a diff_base to narrow and
// pathspecs Git cannot take.
func validateDiffPaths(diffBase string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if diffBase == "" {
		return errors.New("diff_paths narrows the diff of diff_base; add diff_base or drop diff_paths")
	}
	for _, spec := range paths {
		if strings.TrimSpace(spec) == "" || strings.ContainsRune(spec, 0) {
			return fmt.Errorf("diff_paths entry %q is not a Git pathspec", spec)
		}
	}

	return nil
}

// patchSizer reads a unified diff and adds up the bytes each file's section
// takes, the way the review budget counts them.
type patchSizer struct {
	sizes map[string]int64
}

func (sizer *patchSizer) read(src io.Reader) error {
	reader := bufio.NewReaderSize(src, 64<<10)
	var current string
	for {
		line, err := reader.ReadSlice('\n')
		for errors.Is(err, bufio.ErrBufferFull) {
			// A long line belongs to the file being read.
			sizer.add(current, int64(len(line)))
			line, err = reader.ReadSlice('\n')
		}
		if rest, ok := strings.CutPrefix(string(line), "diff --git "); ok {
			current = diffHeaderPath(strings.TrimSuffix(rest, "\n"))
		}
		sizer.add(current, int64(len(line)))
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (sizer *patchSizer) add(name string, size int64) {
	if name != "" {
		sizer.sizes[name] += size
	}
}

// diffHeaderPath reads the path from "a/P b/P". Without renames both sides are
// the same path.
func diffHeaderPath(rest string) string {
	if strings.HasPrefix(rest, `"`) {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return ""
		}
		name, err := strconv.Unquote(quoted)
		if err != nil {
			return ""
		}
		return strings.TrimPrefix(name, "a/")
	}
	length := (len(rest) - len("a/ b/")) / 2
	if length <= 0 || len(rest) < 2+length {
		return ""
	}

	return rest[2 : 2+length]
}

const largestPathsListed = 5

// largestPathsNote names the directories and files that take most of an
// over-budget diff, so the caller can exclude them with diff_paths. It adds up
// the patches of the three comparisons and the untracked files. It is best
// effort: a Git failure leaves the note without the list.
func largestPathsNote(ctx context.Context, checkout string, diff DiffBase, untrackedSizes map[string]int64) string {
	sizes := make(map[string]int64)
	for name, size := range untrackedSizes {
		sizes[name] += size
	}

	env, release, err := reviewDiffEnvironment(ctx, checkout)
	if err == nil {
		defer release()
		for _, comparison := range [][]string{{diff.MergeBase, diff.HeadCommit}, {"--cached", "HEAD"}, nil} {
			sizer := &patchSizer{sizes: sizes}
			args := reviewPatchArgs(comparison, diff.Paths)
			command := reviewGitCommand(ctx, checkout, env, args...)
			stdout, pipeErr := command.StdoutPipe()
			if pipeErr != nil || command.Start() != nil {
				continue
			}
			_ = sizer.read(stdout)
			_ = command.Wait()
		}
	}

	return describeLargestPaths(sizes)
}

type pathSize struct {
	path string
	size int64
}

func describeLargestPaths(sizes map[string]int64) string {
	files := make([]pathSize, 0, len(sizes))
	directories := make(map[string]int64)
	for name, size := range sizes {
		files = append(files, pathSize{name, size})
		// Every ancestor counts, so a nested data folder can show up.
		for dir := path.Dir(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
			directories[dir] += size
		}
	}
	if len(files) == 0 {
		return ""
	}

	dirs := make([]pathSize, 0, len(directories))
	for name, size := range directories {
		dirs = append(dirs, pathSize{name, size})
	}
	rank := func(list []pathSize) []pathSize {
		slices.SortFunc(list, func(a, b pathSize) int {
			if c := cmp.Compare(b.size, a.size); c != 0 {
				return c
			}
			return strings.Compare(a.path, b.path)
		})
		return list[:min(len(list), largestPathsListed)]
	}

	var parts []string
	for _, entry := range rank(dirs) {
		parts = append(parts, fmt.Sprintf("%s/ %s", entry.path, formatSize(entry.size)))
	}
	directoriesText := strings.Join(parts, ", ")
	parts = nil
	for _, entry := range rank(files) {
		parts = append(parts, fmt.Sprintf("%s %s", entry.path, formatSize(entry.size)))
	}

	var note strings.Builder
	note.WriteString(" Largest paths: ")
	if directoriesText != "" {
		note.WriteString("directories " + directoriesText + "; ")
	}
	note.WriteString("files " + strings.Join(parts, ", ") + ". Exclude them with diff_paths, for example :(exclude)PATH, or narrow the diff to what the review needs.")

	return note.String()
}

func formatSize(size int64) string {
	switch {
	case size >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(size)/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(size)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", size)
}
