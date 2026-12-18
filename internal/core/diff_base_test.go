package core

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func commitTestFile(t *testing.T, repo, name, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", name},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", message},
		{"rev-parse", "HEAD"},
	} {
		if _, err := gitOutput(t.Context(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}

	commit, err := gitOutput(t.Context(), repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func TestPreviewShowsTheResolvedDiffBase(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	base := commitTestFile(t, repo, "a.txt", "one\n", "First")
	head := commitTestFile(t, repo, "a.txt", "one\ntwo\n", "Second")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Repository: repo, DiffBase: "HEAD~1"})
	if err != nil {
		t.Fatal(err)
	}
	want := DiffBase{Ref: "HEAD~1", BaseCommit: base, MergeBase: base, HeadCommit: head}
	if preview.DiffBase == nil || !reflect.DeepEqual(*preview.DiffBase, want) {
		t.Fatalf("preview diff_base = %+v, want %+v", preview.DiffBase, want)
	}

	for name, options := range map[string]WorkerStartOptions{
		"no repository": {DiffBase: "HEAD~1"},
		"unknown ref":   {Repository: repo, DiffBase: "origin/nowhere"},
		"option-like":   {Repository: repo, DiffBase: "--output=x"},
	} {
		if _, err := service.PreviewWorkerStart(options); err == nil {
			t.Errorf("%s: preview succeeded", name)
		}
	}
}

func TestDiffBaseFailsOnAWritingWorkerNamingBase(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})

	_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing, DiffBase: "HEAD", Task: "Write"})
	if err == nil || !strings.Contains(err.Error(), "diff_base applies only to read-only workers") || !strings.Contains(err.Error(), "base chooses") {
		t.Fatalf("error = %v, want it to name base", err)
	}
	if len(service.List().Workers) != 0 {
		t.Fatalf("workers = %+v, want none", service.List().Workers)
	}
}

func TestStartWithAnUnknownDiffBaseCreatesNothing(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: make(chan struct{})})

	_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffBase: "origin/nowhere", Task: "Review"})
	if err == nil || !strings.Contains(err.Error(), `"origin/nowhere"`) {
		t.Fatalf("error = %v, want it to name the ref", err)
	}
	if len(service.List().Workers) != 0 {
		t.Fatalf("workers = %+v, want none", service.List().Workers)
	}
	if entries, _ := filepath.Glob(filepath.Join(stateDir, ".review-*")); len(entries) != 0 {
		t.Fatalf("snapshots = %v, want none", entries)
	}
}

func TestFailedStartRemovesTheDiffSnapshot(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	service := newStartupTestService(t, stateDir, startupTestBackend{err: errors.New("runtime unavailable")})

	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffBase: "HEAD~1", Task: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || result.Status != failed {
		t.Fatalf("request = %+v, %v", result, err)
	}
	if entries, _ := filepath.Glob(filepath.Join(stateDir, ".review-*")); len(entries) != 0 {
		t.Fatalf("snapshots after a failed start = %v, want none", entries)
	}
}

func TestDiffSnapshotCoversTheChangeSinceTheMergeBase(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	root := commitTestFile(t, repo, "a.txt", "one\n", "Root")
	git := func(args ...string) {
		t.Helper()
		if _, err := gitOutput(t.Context(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	git("branch", "side")
	// The side branch moves on; the review must not show its change.
	git("checkout", "-q", "side")
	commitTestFile(t, repo, "side.txt", "side only\n", "Side change")
	git("checkout", "-q", "-")
	commitTestFile(t, repo, "a.txt", "one\ntwo\n", "Add two")
	commitTestFile(t, repo, "image.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR", "Add an image")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\nthree\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\nthree\nfour\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}

	diff, err := resolveDiffBase(t.Context(), repo, "side")
	if err != nil {
		t.Fatal(err)
	}
	if diff.MergeBase != root {
		t.Fatalf("merge base = %s, want the root %s", diff.MergeBase, root)
	}
	snapshot := captureDiffSnapshot(t.Context(), repo, *diff)

	if snapshot.Incomplete != "" {
		t.Fatalf("incomplete = %q", snapshot.Incomplete)
	}
	changes := snapshot.Changes
	if !slices.Equal(changes.Committed.Files, []string{"a.txt", "image.png"}) || strings.Contains(changes.Committed.Patch, "side only") ||
		!strings.Contains(changes.Committed.Patch, "+two\n") {
		t.Errorf("committed = %+v", changes.Committed)
	}
	if !strings.Contains(changes.Staged.Patch, "+three\n") || !strings.Contains(changes.Unstaged.Patch, "+four\n") {
		t.Errorf("staged = %q, unstaged = %q", changes.Staged.Patch, changes.Unstaged.Patch)
	}
	if len(snapshot.Untracked) != 1 || snapshot.Untracked[0].Path != "notes.txt" || snapshot.Untracked[0].Content != "untracked\n" {
		t.Errorf("untracked = %+v", snapshot.Untracked)
	}
	if len(snapshot.BinaryFiles) != 1 || snapshot.BinaryFiles[0].Path != "image.png" || snapshot.BinaryFiles[0].Type != "image/png" {
		t.Errorf("binary files = %+v", snapshot.BinaryFiles)
	}
	// The log lists what side does not have, in the checkout's history.
	if log := snapshot.CommitLog; !strings.Contains(log, "Add two") || !strings.Contains(log, "Add an image") ||
		strings.Contains(log, "Root") || strings.Contains(log, "Side change") {
		t.Errorf("commit log = %q", log)
	}
	if changes.BaseCommit != root || snapshot.Diff == nil || snapshot.Diff.BaseCommit != diff.BaseCommit {
		t.Errorf("manifest base = %q, diff = %+v", changes.BaseCommit, snapshot.Diff)
	}
}

func TestDiffSnapshotOverTheBudgetKeepsTheLogAndSaysItIsIncomplete(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	commitTestFile(t, repo, "huge.txt", strings.Repeat("x", reviewBudgetBytes+1024), "Add a huge file")
	diff, err := resolveDiffBase(t.Context(), repo, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatalf("a change over the budget kept the worker from starting: %v", err)
	}

	if !snapshot.tooLarge || !strings.Contains(snapshot.Incomplete, "too large") {
		t.Fatalf("incomplete = %q, tooLarge = %t", snapshot.Incomplete, snapshot.tooLarge)
	}
	if !strings.Contains(snapshot.CommitLog, "Add a huge file") || !slices.Equal(snapshot.Changes.Committed.Files, []string{"huge.txt"}) {
		t.Errorf("log = %q, files = %v", snapshot.CommitLog, snapshot.Changes.Committed.Files)
	}
}

func TestDiffSnapshotNoticesAHeadThatMovedSinceTheStart(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	diff, err := resolveDiffBase(t.Context(), repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	commitTestFile(t, repo, "a.txt", "one\ntwo\n", "Second")

	snapshot := captureDiffSnapshot(t.Context(), repo, *diff)

	if !strings.Contains(snapshot.Incomplete, "moved") {
		t.Fatalf("incomplete = %q, want a note that HEAD moved", snapshot.Incomplete)
	}
}

func TestDiffBasePreambleNamesTheDirectoryAndBothCommits(t *testing.T) {
	t.Parallel()
	var none *DiffBase
	if none.preamble() != "" || (&DiffBase{}).preamble() != "" {
		t.Fatal("a worker without a snapshot got a preamble")
	}

	diff := &DiffBase{Ref: "main", BaseCommit: "aaa", MergeBase: "mmm", HeadCommit: "hhh", Snapshot: "/state/.review-worker_1"}
	text := diff.preamble()
	for _, want := range []string{"/state/.review-worker_1", "main (aaa)", "HEAD (hhh)", "merge base mmm", "committed.patch", "commits.txt", "changes.json"} {
		if !strings.Contains(text, want) {
			t.Errorf("preamble lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "incomplete") {
		t.Errorf("a complete capture got an incomplete note:\n%s", text)
	}

	diff.Incomplete = "change too large to review"
	if text := diff.preamble(); !strings.Contains(text, "The capture is incomplete: change too large to review") {
		t.Errorf("preamble lacks the incomplete note:\n%s", text)
	}
}

func TestRetriedDiffBaseStartReplaysEvenAfterItsRefIsGone(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	gitFixture(t, repo, "tag", "review-base")
	commitTestFile(t, repo, "a.txt", "one\ntwo\n", "Second")
	stateDir, entered := t.TempDir(), make(chan struct{})
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: entered})
	input := StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffBase: "review-base", SubmissionID: "retry", Task: "Review"}

	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	gitFixture(t, repo, "tag", "-d", "review-base")
	commitTestFile(t, repo, "a.txt", "one\ntwo\nthree\n", "Third")

	again, err := service.Start(input)
	if err != nil || again.RequestID != first.RequestID || again.WorkerID != first.WorkerID {
		t.Fatalf("retry = %+v, %v; want receipt %+v", again, err, first)
	}

	// A new submission with the missing ref still fails before any worker exists.
	input.SubmissionID = "other"
	if _, err := service.Start(input); err == nil || !strings.Contains(err.Error(), `"review-base"`) {
		t.Fatalf("new submission error = %v, want it to name the ref", err)
	}
	if snapshots, _ := filepath.Glob(filepath.Join(stateDir, ".review-*")); len(snapshots) != 1 {
		t.Fatalf("snapshots = %v, want only the first worker's", snapshots)
	}
}

func TestStartupRemovesOnlyStaleDiffSnapshots(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	entered := make(chan struct{})
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: entered})
	live, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffBase: "HEAD~1", Task: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	snapshot := func(id string, marker, commits bool) string {
		t.Helper()
		path := filepath.Join(stateDir, ".review-"+id)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		for name, create := range map[string]bool{".owned-by-" + id: marker, "commits.txt": commits} {
			if create {
				if err := os.WriteFile(filepath.Join(path, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return path
	}
	unknown := snapshot("worker_unknown", true, true)
	noCommits := snapshot("worker_review", true, false)
	noMarker := snapshot("worker_unowned", false, true)
	wrongMarker := snapshot("worker_wrong", true, true)
	if err := os.Rename(filepath.Join(wrongMarker, ".owned-by-worker_wrong"), filepath.Join(wrongMarker, ".owned-by-worker_other")); err != nil {
		t.Fatal(err)
	}

	sweep := func() {
		service.mu.Lock()
		defer service.mu.Unlock()
		service.removeStaleDiffSnapshots()
	}
	sweep()

	if _, err := os.Stat(unknown); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the snapshot of an unknown worker stayed: %v", err)
	}
	liveSnapshot := filepath.Join(stateDir, ".review-"+live.WorkerID)
	for name, path := range map[string]string{
		"the live worker's snapshot": liveSnapshot, "a review snapshot": noCommits,
		"a directory without a marker": noMarker, "a directory with another worker's marker": wrongMarker,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}

	// A worker that closed without removing its directory, as after a crash.
	service.mu.Lock()
	for _, run := range service.workers {
		if run.worker.ID == live.WorkerID {
			run.worker.Closed = true
		}
	}
	service.mu.Unlock()
	sweep()
	if _, err := os.Stat(liveSnapshot); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the snapshot of a closed worker stayed: %v", err)
	}
}
