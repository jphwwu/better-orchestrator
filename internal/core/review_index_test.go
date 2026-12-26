package core

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestDiffSnapshotIndexReadsAWholeFileWithinALargePatch(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	base := commitTestFile(t, repo, "base.txt", "base\n", "Base")
	const selected = "middle with a tab\t雪.txt"
	const beginning = "selected file begins"
	const end = "selected file ends"
	longLine := "long line starts:" + strings.Repeat("aé🙂\r\\", 1500) + ":long line ends"
	middle := beginning + "\n" + strings.Repeat("middle of selected file\n", 12000) + longLine + "\n" + end + "\n"
	commitTestFile(t, repo, "a b.txt", "other file before\n", "First file")
	commitTestFile(t, repo, selected, middle, "Selected file")
	commitTestFile(t, repo, "z.txt", "other file after\n", "Last file")
	git := func(args ...string) {
		t.Helper()
		if _, err := gitOutput(t.Context(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	git("config", "diff.noprefix", "true")
	git("config", "core.quotepath", "false")
	writeTestFile(t, repo, selected, middle+"staged marker\n")
	git("add", selected)
	writeTestFile(t, repo, selected, middle+"staged marker\nunstaged marker\n")
	writeTestFile(t, repo, "notes.txt", "untracked marker")

	diff, err := resolveDiffBase(t.Context(), repo, base)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{requestState: requestState{stateDir: t.TempDir()}}
	for _, selection := range []struct {
		id    string
		paths []string
	}{
		{id: "all"},
		{id: "filtered", paths: []string{":(literal)" + selected}},
	} {
		t.Run(selection.id, func(t *testing.T) {
			diff.Paths = selection.paths
			captured, err := service.writeDiffSnapshot(t.Context(), Worker{ID: selection.id, DiffBase: diff}, repo)
			if err != nil {
				t.Fatal(err)
			}
			if captured.Incomplete != "" {
				t.Fatalf("capture incomplete: %s", captured.Incomplete)
			}
			read := func(file string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(captured.Snapshot, file))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}

			patch := read("committed.patch")
			longOffset := strings.Index(patch, "+"+longLine+"\n")
			if len(patch) <= 256<<10 || longOffset < 0 {
				t.Fatalf("raw patch did not retain the long line or exceed 256 KiB (%d bytes)", len(patch))
			}
			longLineNumber := strings.Count(patch[:longOffset], "\n") + 1
			decoder := json.NewDecoder(strings.NewReader(read(snapshotIndexName)))
			files := make(map[string][]string)
			var paths []string
			var selectedPatch strings.Builder
			selectedParts := 0
			var staged, unstaged strings.Builder
			for {
				var entry snapshotReadRange
				if err := decoder.Decode(&entry); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(paths, entry.Path) {
					paths = append(paths, entry.Path)
				}
				lines, ok := files[entry.File]
				if !ok {
					lines = slices.Collect(strings.SplitAfterSeq(read(entry.File), "\n"))
					files[entry.File] = lines
				}
				if entry.Offset < 1 || entry.Limit < 1 || entry.Limit > snapshotReadLines ||
					entry.Offset-1+entry.Limit > len(lines) {
					t.Fatalf("invalid range %+v", entry)
				}
				chunk := lines[entry.Offset-1 : entry.Offset-1+entry.Limit]
				if len(strings.Join(chunk, "")) > snapshotReadBytes {
					t.Fatalf("unbounded range %+v", entry)
				}
				for _, line := range chunk {
					if len(line) > snapshotReadLineBytes {
						t.Fatalf("unbounded line in %+v", entry)
					}
				}
				if entry.Path != selected {
					continue
				}
				switch entry.File {
				case "committed.patch":
					selectedPatch.WriteString(strings.Join(chunk, ""))
				case "committed.patch.long-lines":
					if entry.SourceLine != longLineNumber {
						t.Fatalf("long-line range points to %d, want %d", entry.SourceLine, longLineNumber)
					}
					selectedParts++
					for _, fragment := range chunk {
						part, err := strconv.Unquote(strings.TrimSuffix(fragment, "\n"))
						if err != nil {
							t.Fatal(err)
						}
						selectedPatch.WriteString(part)
					}
				case "staged.patch":
					staged.WriteString(strings.Join(chunk, ""))
				case "unstaged.patch":
					unstaged.WriteString(strings.Join(chunk, ""))
				}
			}

			gotPatch := selectedPatch.String()
			wantBody := "+" + strings.ReplaceAll(strings.TrimSuffix(middle, "\n"), "\n", "\n+") + "\n"
			if !strings.HasPrefix(gotPatch, "diff --git ") || !strings.Contains(gotPatch, "\n+"+beginning+"\n") ||
				!strings.HasSuffix(gotPatch, wantBody) || selectedParts < 2 || !strings.Contains(patch, gotPatch) {
				t.Fatalf("selected ranges did not recover the whole file (%d bytes in total, %d long-line ranges)", len(gotPatch), selectedParts)
			}
			if !strings.Contains(staged.String(), "+staged marker\n") || !strings.Contains(unstaged.String(), "+unstaged marker\n") {
				t.Fatal("index omitted the staged or unstaged range for the selected file")
			}
			wantPaths := []string{"a b.txt", selected, "z.txt", "notes.txt"}
			if len(selection.paths) > 0 {
				wantPaths = []string{selected}
			}
			if !slices.Equal(paths, wantPaths) {
				t.Fatalf("index paths = %q, want %q", paths, wantPaths)
			}
		})
	}
}
