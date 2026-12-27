package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWIPResetTreatsOldRecordsAsReadOnly(t *testing.T) {
	tree := newWIPTree(t, "WIP: w (failed)")
	writeTestFile(t, filepath.Join(tree.metadata.GitDir, wipCommitFile), tree.wip+"\n")
	evidence, err := InspectWIPEvidence(tree.metadata.GitDir, tree.metadata.Branch)
	if err != nil || evidence.Commit != tree.wip || evidence.State != "unproven" {
		t.Fatalf("older record = %+v, %v", evidence, err)
	}
	assertResetRefused(t, tree.testWorktree, "git reset --soft HEAD~1", "legacy ID has no publication evidence")
	assertResetRefused(t, tree.testWorktree, "git reset --soft "+tree.wip+"~1", "exact spelling does not prove a legacy ID")
}

func TestWIPResetPreservesARefChangedAfterVerification(t *testing.T) {
	tree := newWIPTree(t, "WIP: w (failed)")
	runGit(t, tree.checkout, "commit", "-q", "--allow-empty", "-m", "Intervening commit")
	foreign := runGit(t, tree.checkout, "rev-parse", "HEAD")
	ref := "refs/heads/" + tree.metadata.Branch
	runGit(t, tree.checkout, "update-ref", ref, tree.wip, foreign)

	result, err := fixtureGitCommand(t, tree.testWorktree, "git reset --soft "+tree.wip+"~1", func(_ string, args []string) *exec.Cmd {
		if args[0] == "update-ref" {
			runGit(t, tree.checkout, "update-ref", ref, foreign, tree.wip)
		}
		return exec.CommandContext(t.Context(), "git", args...)
	})
	if err != nil || result.ExitCode == 0 {
		t.Fatalf("reset after a competing ref update = %+v, %v", result, err)
	}
	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); head != foreign {
		t.Fatalf("HEAD = %s, want the intervening commit %s", head, foreign)
	}
	if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "" {
		t.Fatalf("the refused reset modified the index or files: %q", status)
	}
}

// The record names the request whose work the commit holds, so a subject or a
// position on the branch never has to stand in for it.
func TestWIPEvidenceNamesTheRequestTheCommitSaved(t *testing.T) {
	tree := newTestWorktree(t)
	metadata := tree.metadata
	metadata.WIPRequest = "request_one"
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "partial\n")
	commit, err := CommitWIP(t.Context(), tree.checkout, metadata, "WIP: w (failed)")
	if err != nil {
		t.Fatal(err)
	}

	evidence, err := InspectWIPEvidence(tree.metadata.GitDir, tree.metadata.Branch)
	if err != nil || evidence.Commit != commit || evidence.State != "verified" || evidence.Request != "request_one" ||
		evidence.Recovered || evidence.RecoveryReset != "git reset --soft "+commit+"~1" {
		t.Fatalf("evidence = %+v, %v", evidence, err)
	}

	// A record of an older build names no request.
	writeTestFile(t, filepath.Join(tree.metadata.GitDir, wipCommitFile), `{"Version":1,"Operation":"older","Branch":"`+
		tree.metadata.Branch+`","Before":"`+runGit(t, tree.checkout, "rev-parse", "HEAD~1")+`","Commit":"`+commit+`"}`)
	evidence, err = InspectWIPEvidence(tree.metadata.GitDir, tree.metadata.Branch)
	if err != nil || evidence.Commit != commit || evidence.State != "verified" || evidence.Request != "" {
		t.Fatalf("older record: evidence = %+v, %v", evidence, err)
	}
}

// wipTree is a worktree whose branch tip is a WIP commit the service made.
type wipTree struct {
	testWorktree
	base, wip string
}

func newWIPTree(t *testing.T, subject string) wipTree {
	t.Helper()
	tree := newTestWorktree(t)
	base := runGit(t, tree.checkout, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")
	writeTestFile(t, filepath.Join(tree.checkout, "new.txt"), "new\n")

	wip, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, subject)
	if err != nil || wip == "" {
		t.Fatalf("CommitWIP = %q, %v", wip, err)
	}

	return wipTree{testWorktree: tree, base: base, wip: wip}
}

func TestResetSoftDissolvesTheServicesWIPCommitOnce(t *testing.T) {
	tree := newWIPTree(t, "WIP: w (canceled)")

	result, err := RunGit(t.Context(), "git reset --soft HEAD~1", tree.checkout, tree.metadata)

	if err != nil || result.ExitCode != 0 {
		t.Fatalf("reset = %+v, %v", result, err)
	}
	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); head != tree.base {
		t.Errorf("HEAD = %s, want the commit before the WIP commit %s", head, tree.base)
	}
	if status := runGit(t, tree.checkout, "status", "--porcelain"); status != "M  a.txt\nA  new.txt" {
		t.Errorf("status = %q, want the WIP changes kept and staged", status)
	}
	if contents, err := os.ReadFile(filepath.Join(tree.checkout, "a.txt")); err != nil || string(contents) != "worker\n" {
		t.Errorf("a.txt = %q, %v", contents, err)
	}
	if branch := runGit(t, tree.repository, "rev-parse", "better-orchestrator/w1"); branch != tree.base {
		t.Errorf("branch = %s, want %s", branch, tree.base)
	}
	if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, "index.lock")); !os.IsNotExist(err) {
		t.Errorf("index.lock stayed behind: %v", err)
	}

	// The commit that follows is an ordinary one, with the worker's message.
	commit, err := RunGit(t.Context(), "git commit -qm 'Add the feature'", tree.checkout, tree.metadata)
	if err != nil || commit.ExitCode != 0 {
		t.Fatalf("commit after the reset = %+v, %v", commit, err)
	}
	if subject := runGit(t, tree.checkout, "log", "-1", "--format=%s"); subject != "Add the feature" {
		t.Errorf("subject = %q", subject)
	}
	if count := runGit(t, tree.checkout, "rev-list", "--count", tree.base+"..HEAD"); count != "1" {
		t.Errorf("commits after the base = %s, want 1", count)
	}
	assertResetRefused(t, tree.testWorktree, "git reset --soft HEAD~1", "after the WIP commit was dissolved")
}

func TestResetSoftDissolvesOnlyTheLatestWIPCommit(t *testing.T) {
	tree := newWIPTree(t, "WIP: w (canceled)")
	runGit(t, tree.checkout, "reset", "-q", "--soft", tree.base)
	runGit(t, tree.checkout, "reset", "-q")
	writeTestFile(t, filepath.Join(tree.checkout, "later.txt"), "later\n")
	later, err := CommitWIP(t.Context(), tree.checkout, tree.metadata, "WIP: w (failed)")
	if err != nil || later == "" || later == tree.wip {
		t.Fatalf("second CommitWIP = %q, %v", later, err)
	}

	result, err := RunGit(t.Context(), "git reset --soft HEAD~1", tree.checkout, tree.metadata)

	if err != nil || result.ExitCode != 0 {
		t.Fatalf("reset = %+v, %v", result, err)
	}
	if head := runGit(t, tree.checkout, "rev-parse", "HEAD"); head != tree.base {
		t.Errorf("HEAD = %s, want %s", head, tree.base)
	}
}

func TestResetSoftNeedsHeadToBeTheWIPCommitTheServiceRecorded(t *testing.T) {
	t.Run("a commit the worker named like a WIP commit", func(t *testing.T) {
		tree := newTestWorktree(t)
		writeTestFile(t, filepath.Join(tree.checkout, "a.txt"), "worker\n")
		result, err := RunGit(t.Context(), "git add -A && git commit -qm 'WIP: w (canceled)'", tree.checkout, tree.metadata)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("commit = %+v, %v", result, err)
		}

		assertResetRefused(t, tree, "git reset --soft HEAD~1", "a commit named like a WIP commit")
	})

	t.Run("a commit after the WIP commit", func(t *testing.T) {
		tree := newWIPTree(t, "WIP: w (restarted)")
		writeTestFile(t, filepath.Join(tree.checkout, "more.txt"), "more\n")
		result, err := RunGit(t.Context(), "git add -A && git commit -qm 'Build on the WIP commit'", tree.checkout, tree.metadata)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("commit = %+v, %v", result, err)
		}

		assertResetRefused(t, tree.testWorktree, "git reset --soft HEAD~1", "a reset past the WIP commit")
	})

	t.Run("a worker commit with the WIP subject on top of the WIP commit", func(t *testing.T) {
		tree := newWIPTree(t, "WIP: w (failed)")
		writeTestFile(t, filepath.Join(tree.checkout, "more.txt"), "more\n")
		result, err := RunGit(t.Context(), "git add -A && git commit -qm 'WIP: w (failed)'", tree.checkout, tree.metadata)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("commit = %+v, %v", result, err)
		}

		assertResetRefused(t, tree.testWorktree, "git reset --soft HEAD~1", "an imitation on top of the WIP commit")
	})

	t.Run("a branch without any WIP commit", func(t *testing.T) {
		assertResetRefused(t, newTestWorktree(t), "git reset --soft HEAD~1", "a branch the service never committed on")
	})

	t.Run("a worker that must not commit", func(t *testing.T) {
		tree := newWIPTree(t, "WIP: w (canceled)")
		tree.metadata.NoCommit = true

		assertResetRefused(t, tree.testWorktree, "git reset --soft HEAD~1", "commit: never")
	})

	t.Run("a merge in progress", func(t *testing.T) {
		tree := newWIPTree(t, "WIP: w (canceled)")
		writeTestFile(t, filepath.Join(tree.metadata.GitDir, "MERGE_HEAD"), tree.base+"\n")

		assertResetRefused(t, tree.testWorktree, "git reset --soft HEAD~1", "a merge in progress")
	})
}

func TestResetRefusesEveryFormExceptSoftHeadTilde1(t *testing.T) {
	tree := newWIPTree(t, "WIP: w (canceled)")
	for _, command := range []string{
		"git reset", "git reset --soft", "git reset --soft HEAD", "git reset --soft HEAD~2", "git reset --soft HEAD^", "git reset --soft HEAD~1 --",
		"git reset --soft HEAD~1 a.txt", "git reset --soft -- a.txt", "git reset --soft " + tree.base, "git reset --soft main",
		"git reset --mixed HEAD~1", "git reset --hard HEAD~1", "git reset --hard", "git reset --keep HEAD~1", "git reset --merge HEAD~1",
		"git reset HEAD~1", "git reset -q --soft HEAD~1", "git reset --soft --hard HEAD~1", "git reset --soft=HEAD~1",
		"git reset --soft HEAD~1 --hard", "git reset --hard HEAD~1 && git reset --soft HEAD~1",
		"git reset --soft HEAD~1 | cat", "git reset --soft HEAD~1 > out.txt",
		"git -C . reset --soft HEAD~1", "git reset --soft 'HEAD~1'x", "git reset --soft HEAD~01",
	} {
		assertResetRefused(t, tree.testWorktree, command, command)
	}
}

func TestResetSoftIsRoutedOnEveryRuntimeShell(t *testing.T) {
	scope, checkout := testScope(t)

	for command, want := range map[string]Verdict{
		"git reset --soft HEAD~1":             Commit,
		"git reset --hard HEAD~1":             DenyCommit,
		"git reset":                           DenyCommit,
		"git reset --soft HEAD~2":             DenyCommit,
		"git reset --soft HEAD~1 && git diff": DenyCommit,
		"git -C . reset --soft HEAD~1":        DenyCommit,
	} {
		if got := RouteRuntimeShell(command, checkout, &scope, true); got != want {
			t.Errorf("RouteRuntimeShell(%q) = %s, want %s", command, got, want)
		}
		if got := ClassifyRuntimeShell(command, checkout, &scope, true); got != want {
			t.Errorf("ClassifyRuntimeShell(%q) = %s, want %s", command, got, want)
		}
	}
	if got := RouteRuntimeShell("git reset --soft HEAD~1", checkout, &scope, false); got != DenyCommit {
		t.Errorf("a background reset = %s, want a refusal", got)
	}

	if got := Classify("git reset --soft HEAD~1", checkout, scope); got != Commit {
		t.Errorf("Classify = %s, want Commit", got)
	}
	scope.NoCommit = true
	if got := Classify("git reset --soft HEAD~1", checkout, scope); got == Commit {
		t.Error("a worker with commit: never may not reset")
	}
}

func TestDeclinedResetExplainsTheOneAllowedForm(t *testing.T) {
	hint := DeclinedGit("git reset --hard HEAD~1")

	if !strings.Contains(hint, "git reset --soft HEAD~1") || !strings.Contains(hint, "WIP commit") {
		t.Errorf("hint = %q, want the one allowed reset named", hint)
	}
}

// assertResetRefused runs command through the broker and checks that HEAD, the
// branch and the files stay as they were.
func assertResetRefused(t *testing.T, tree testWorktree, command, why string) {
	t.Helper()
	head := runGit(t, tree.checkout, "rev-parse", "HEAD")
	status := runGit(t, tree.checkout, "status", "--porcelain")

	result, err := RunGit(t.Context(), command, tree.checkout, tree.metadata)

	if err == nil && result.ExitCode == 0 {
		t.Errorf("%s: %q ran: %+v", why, command, result)
	}
	if got := runGit(t, tree.checkout, "rev-parse", "HEAD"); got != head {
		t.Errorf("%s: %q moved HEAD from %s to %s", why, command, head, got)
	}
	if got := runGit(t, tree.checkout, "status", "--porcelain"); got != status {
		t.Errorf("%s: %q changed the status from %q to %q", why, command, status, got)
	}
	if _, err := os.Stat(filepath.Join(tree.metadata.GitDir, "index.lock")); !os.IsNotExist(err) {
		t.Errorf("%s: %q left index.lock behind: %v", why, command, err)
	}
}
