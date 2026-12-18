package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, repo, name, content string) {
	t.Helper()
	path := filepath.Join(repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDiffPathsNarrowTrackedAndUntrackedFiles(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	writeTestFile(t, repo, "app.py", "print(1)\n")
	writeTestFile(t, repo, "page.html", "<p>\n")
	writeTestFile(t, repo, "data/raw.csv", "1,2\n")
	writeTestFile(t, repo, "notes.md", "notes\n")
	if _, err := gitOutput(t.Context(), repo, "add", "app.py"); err != nil {
		t.Fatal(err)
	}
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Repository: repo, DiffBase: "HEAD", DiffPaths: []string{"*.py", "*.html"}})
	if err != nil {
		t.Fatal(err)
	}
	if preview.DiffBase == nil || !slices.Equal(preview.DiffBase.Paths, []string{"*.py", "*.html"}) {
		t.Fatalf("preview diff_base = %+v, want the filter", preview.DiffBase)
	}

	snapshot := captureDiffSnapshot(t.Context(), repo, *preview.DiffBase)
	if snapshot.Incomplete != "" {
		t.Fatalf("incomplete = %q", snapshot.Incomplete)
	}
	if !slices.Equal(snapshot.Changes.Staged.Files, []string{"app.py"}) {
		t.Errorf("staged files = %v", snapshot.Changes.Staged.Files)
	}
	// The untracked HTML file is in, the untracked CSV and Markdown files are not.
	if !slices.Equal(snapshot.Changes.Untracked, []string{"page.html"}) {
		t.Errorf("untracked = %v, want only page.html", snapshot.Changes.Untracked)
	}

	excluded := captureDiffSnapshot(t.Context(), repo, DiffBase{BaseCommit: preview.DiffBase.BaseCommit, MergeBase: preview.DiffBase.MergeBase,
		HeadCommit: preview.DiffBase.HeadCommit, Paths: []string{":(exclude)data", ":(exclude)*.md"}})
	if !slices.Equal(excluded.Changes.Untracked, []string{"page.html"}) && !slices.Equal(excluded.Changes.Untracked, []string{"app.py", "page.html"}) {
		t.Errorf("untracked with exclusions = %v", excluded.Changes.Untracked)
	}
	for _, name := range excluded.Changes.Untracked {
		if strings.HasPrefix(name, "data/") || name == "notes.md" {
			t.Errorf("excluded file %s is in the diff", name)
		}
	}
}

func TestDiffPathsWithoutDiffBaseAreRefused(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})

	_, err := service.PreviewWorkerStart(WorkerStartOptions{Repository: repo, DiffPaths: []string{"*.py"}})
	if err == nil || !strings.Contains(err.Error(), "diff_base") {
		t.Fatalf("preview error = %v, want it to name diff_base", err)
	}
	_, err = service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffPaths: []string{"*.py"}, Task: "Review"})
	if err == nil || !strings.Contains(err.Error(), "diff_base") {
		t.Fatalf("start error = %v, want it to name diff_base", err)
	}
	if len(service.List().Workers) != 0 {
		t.Fatalf("workers = %+v, want none", service.List().Workers)
	}
}

func TestDiffOverTheBudgetNamesTheLargestPaths(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	writeTestFile(t, repo, "data/raw/big.csv", strings.Repeat("x", reviewBudgetBytes+1024)+"\n")
	writeTestFile(t, repo, "data/small.csv", "1,2\n")
	writeTestFile(t, repo, "src/app.py", "print(1)\n")
	if _, err := gitOutput(t.Context(), repo, "add", "data/small.csv"); err != nil {
		t.Fatal(err)
	}
	diff, err := resolveDiffBase(t.Context(), repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.tooLarge {
		t.Fatalf("incomplete = %q, want too large", snapshot.Incomplete)
	}
	for _, want := range []string{"directories data/ ", "data/raw/ ", "files data/raw/big.csv 8.0 MiB", "diff_paths", ":(exclude)"} {
		if !strings.Contains(snapshot.Incomplete, want) {
			t.Errorf("incomplete = %q, want it to contain %q", snapshot.Incomplete, want)
		}
	}

	// Excluding the named directory brings the diff back under the budget.
	diff.Paths = []string{":(exclude)data/raw"}
	snapshot, err = captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.tooLarge || snapshot.Incomplete != "" || !slices.Equal(snapshot.Changes.Untracked, []string{"src/app.py"}) {
		t.Errorf("incomplete = %q, untracked = %v", snapshot.Incomplete, snapshot.Changes.Untracked)
	}
}

func TestDiffOverTheBudgetNamesTrackedPatchesToo(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	if err := os.MkdirAll(filepath.Join(repo, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	commitTestFile(t, repo, "logs/huge.txt", strings.Repeat("y", reviewBudgetBytes+1024), "Add logs")
	diff, err := resolveDiffBase(t.Context(), repo, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snapshot.Incomplete, "logs/ 8.0 MiB") || !strings.Contains(snapshot.Incomplete, "logs/huge.txt 8.0 MiB") {
		t.Errorf("incomplete = %q, want logs/ and logs/huge.txt with their size", snapshot.Incomplete)
	}
}

func TestDiffPathsSurviveRestartRecordAndShowInThePreamble(t *testing.T) {
	t.Parallel()
	diff := DiffBase{Ref: "main", Snapshot: "/tmp/snap", Paths: []string{"*.py"}}
	if text := diff.preamble(); !strings.Contains(text, "*.py") {
		t.Errorf("preamble = %q, want the filter", text)
	}
	clone := diff.clone()
	clone.Paths[0] = "x"
	if diff.Paths[0] != "*.py" {
		t.Error("clone shares the filter")
	}

	settings := startSettings{Role: readOnly, Runtime: RuntimeOpenCode, DiffBase: &diff}
	input, err := settings.restartInput(RestartInput{Model: "other"}, ReviewerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if input.DiffBase != "main" || !slices.Equal(input.DiffPaths, []string{"*.py"}) {
		t.Errorf("restart input = %q %v", input.DiffBase, input.DiffPaths)
	}
}
