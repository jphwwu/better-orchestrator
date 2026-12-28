package core

import (
	"strings"
	"testing"
)

func TestDiffCommitFilesKeepFilteredHistoryAndShowBothSidesOfAMergeRename(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	base := commitTestFile(t, repo, "old name", "one\n", "First")
	gitFixture(t, repo, "checkout", "-qb", "side")
	gitFixture(t, repo, "mv", "old name", "new\tname\nline")
	gitFixture(t, repo, "commit", "-qm", "Rename")
	gitFixture(t, repo, "checkout", "-q", "-")
	commitTestFile(t, repo, "hidden", "two\n", "Other work")
	gitFixture(t, repo, "merge", "--no-ff", "-m", "Merge side", "side")
	diff, err := resolveDiffBase(t.Context(), repo, base)
	if err != nil {
		t.Fatal(err)
	}
	diff.Paths = []string{":(exclude)hidden"}
	plain, err := captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatal(err)
	}
	if want := gitFixture(t, repo, "log", "--format=medium", base+"..HEAD", "--"); plain.CommitLog != want+"\n" {
		t.Fatalf("default log = %q, want %q", plain.CommitLog, want)
	}

	diff.CommitFiles = true
	snapshot, err := captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatal(err)
	}
	log := snapshot.CommitLog
	if !strings.Contains(log, "Other work") || strings.Contains(log, "hidden") {
		t.Errorf("filter should keep the message but omit the file: %q", log)
	}
	for _, subject := range []string{"Rename", "Merge side"} {
		_, after, found := strings.Cut(log, "    "+subject+"\n")
		files, _, _ := strings.Cut(after, "\ncommit ")
		if !found || !strings.Contains(files, "D\told name\n") || !strings.Contains(files, "A\t\"new\\tname\\nline\"\n") {
			t.Errorf("missing rename for %s in %q", subject, log)
		}
	}
}

func TestDiffCommitFilesWarnEvenWhenTheWholeSnapshotAlsoExceedsItsBudget(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	base := commitTestFile(t, repo, "a.txt", "one\n", "First")
	// Leave room for the commit header and only part of the long path.
	writeTestFile(t, repo, "long-"+strings.Repeat("x", 220), "two\n")
	gitFixture(t, repo, "add", ".")
	writeTestFile(t, repo, "message", strings.Repeat("m", commitLogBudgetBytes-210))
	gitFixture(t, repo, "commit", "-qF", "message")
	writeTestFile(t, repo, "message", strings.Repeat("x", reviewBudgetBytes))
	diff, err := resolveDiffBase(t.Context(), repo, base)
	if err != nil {
		t.Fatal(err)
	}
	diff.CommitFiles = true
	snapshot, err := captureDiff(t.Context(), repo, *diff)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.CommitLog) > commitLogBudgetBytes || !strings.Contains(snapshot.CommitLog, "mmmm") || strings.Contains(snapshot.CommitLog, "long-") {
		t.Errorf("log ends at %d bytes with %.60q", len(snapshot.CommitLog), snapshot.CommitLog[max(0, len(snapshot.CommitLog)-60):])
	}
	diff.Snapshot, diff.Incomplete = "/snapshot", snapshot.Incomplete
	if text := diff.preamble(); !strings.Contains(text, "first parent") || !strings.Contains(text, "commit file lists are incomplete") {
		t.Errorf("missing merge or truncation guidance: %s", text)
	}
	if !strings.Contains(snapshot.Incomplete, "too large") || !strings.Contains(snapshot.Incomplete, "commit file lists are incomplete") {
		t.Errorf("incomplete = %q", snapshot.Incomplete)
	}
}

func TestDiffCommitFilesRequireDiffBase(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})
	input := StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffCommitFiles: true, Task: "Review"}
	if _, err := service.PreviewWorkerStart(input.Options()); err == nil || !strings.Contains(err.Error(), "diff_base") {
		t.Errorf("preview error = %v, want it to name diff_base", err)
	}
	if _, err := service.Start(input); err == nil || !strings.Contains(err.Error(), "diff_base") {
		t.Errorf("start error = %v, want it to name diff_base", err)
	}
}

func TestDiffCommitFilesSurviveRestartAndDistinguishRetries(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "a.txt", "one\n", "First")
	entered := make(chan struct{})
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: entered})
	input := StartInput{Repository: repo, Runtime: RuntimeOpenCode, DiffBase: "HEAD~1", DiffCommitFiles: true, Task: "Review", SubmissionID: "review"}
	start, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	waitForStartupBackend(t, service, start.RequestID, entered)
	settings := service.List().Workers[0].startSettings()
	if restart, err := settings.restartInput(RestartInput{Model: "other"}, ReviewerOptions{}); err != nil || !restart.DiffCommitFiles {
		t.Errorf("restart option = %t, %v", restart.DiffCommitFiles, err)
	}
	input.DiffCommitFiles = false
	if _, err := service.Start(input); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Errorf("retry with changed commit file option = %v", err)
	}
}
