package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type changesBackend struct {
	silenceBackend
	started chan worker.Request
	finish  chan struct{}
}

func (b changesBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	select {
	case b.started <- req:
	case <-req.Service.Done():
		return nil, "", req.Service.Err()
	}
	select {
	case <-b.finish:
		return nil, "done", nil
	case <-req.Service.Done():
		return nil, "", req.Service.Err()
	}
}

type changesFixture struct {
	service *Service
	receipt Receipt
	req     worker.Request
	started <-chan worker.Request
	finish  chan struct{}
}

func startChangesFixture(t *testing.T) (*changesFixture, *Worktree) {
	t.Helper()
	return startChangesInRepository(t, initStartupTestRepository(t))
}

func startChangesInRepository(t *testing.T, repository string) (*changesFixture, *Worktree) {
	t.Helper()
	backend := changesBackend{started: make(chan worker.Request), finish: make(chan struct{})}
	f := &changesFixture{service: newStartupTestService(t, t.TempDir(), startupTestBackend{}), started: backend.started, finish: backend.finish}
	f.service.backends.Register(worker.Codex, backend)
	receipt, err := f.service.Start(StartInput{Repository: repository, Role: writing, Task: "Run tests", WorkerOwner: WorkerOwner{OwnerID: "owner"}})
	if err != nil {
		t.Fatal(err)
	}
	f.receipt = receipt
	f.service.mu.Lock()
	done := f.service.requests[receipt.RequestID].done
	f.service.mu.Unlock()
	select {
	case f.req = <-backend.started:
	case <-done:
		status, _ := f.service.Status(receipt.RequestID)
		t.Fatalf("request failed before reaching backend: %s", status.Error)
	}
	status, err := f.service.Status(receipt.RequestID)
	if err != nil || status.Worktree == nil {
		t.Fatalf("worker worktree: %+v, %v", status.Worktree, err)
	}
	return f, status.Worktree
}

func (f *changesFixture) testEvent(status, command string, exit *int) {
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "test", Kind: "exec", Call: command, Status: status, ExitCode: exit})
}

func finishChangesFixture(t *testing.T, f *changesFixture) Request {
	t.Helper()
	close(f.finish)
	result, err := f.service.Wait(t.Context(), f.receipt.RequestID)
	if err != nil || result.Status != completed {
		t.Fatalf("request result: %s (%v): %s", result.Status, err, result.Error)
	}
	return result
}

func inspectChanges(t *testing.T, service *Service, id string, patch bool) RequestChanges {
	t.Helper()
	result, err := service.InspectRequestChanges(t.Context(), id, patch)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRequestChangesCompareTestAndFinishAtInspectionTime(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	if _, err := f.service.InspectRequestChanges(t.Context(), f.receipt.RequestID, false); err == nil || !strings.Contains(err.Error(), "not finished") {
		t.Fatalf("active request: %v", err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tree.Path, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := gitOutput(t.Context(), tree.Path, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write("tracked", "commit\n")
	git("add", "tracked")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Worker commit")
	head := git("rev-parse", "HEAD")
	write("staged", strings.Repeat("x", 70000))
	git("add", "staged")
	write("tracked", "unstaged\n")
	write("untracked\nfile", "tested")

	zero := 0
	f.testEvent(toolRunning, "go test ./...", nil)
	f.testEvent(completed, "go test ./...", &zero)
	result := finishChangesFixture(t, f)
	if result.Revision.Head != tree.BaseCommit || result.Revision.Changes != "" {
		t.Fatalf("request start revision replaced: %+v", result.Revision)
	}

	index := filepath.Join(tree.GitDir, "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	refs := git("show-ref")
	review := inspectChanges(t, f.service, result.RequestID, true)
	changes, test := review.Worktree, review.Test
	if review.WorkerID != f.receipt.WorkerID || review.RequestID != result.RequestID || review.FinishMatch != "verified" ||
		changes.Unavailable != "" || changes.Path != tree.Path || changes.Branch != tree.Branch || changes.BaseCommit != tree.BaseCommit ||
		changes.CurrentBranch != tree.Branch || changes.Revision.Head != head || changes.Revision.Changes == "" {
		t.Fatalf("wrong checkout or request: %+v", review)
	}
	if test == nil || test.Command != "go test ./..." || test.Result != "passed" || test.Match != "verified" ||
		test.StartedAt.IsZero() || test.RequestID != result.RequestID || test.ItemID != "test" || test.TurnID != "turn" {
		t.Fatalf("recorded test: %+v", test)
	}
	if !slices.Equal(changes.Committed.Files, []string{"tracked"}) || !slices.Equal(changes.Staged.Files, []string{"staged"}) ||
		!slices.Equal(changes.Unstaged.Files, []string{"tracked"}) || !slices.Equal(changes.Untracked, []string{"untracked\nfile"}) ||
		!strings.Contains(changes.Committed.Patch, "+commit") || !changes.Staged.Truncated || !strings.Contains(changes.Unstaged.Patch, "+unstaged") {
		t.Fatal("missing change category, patch, or truncation flag")
	}
	after, err := os.ReadFile(index)
	if err != nil || !slices.Equal(after, before) || refs != git("show-ref") {
		t.Fatal("inspection modified the index or refs", err)
	}
	if data, err := os.ReadFile(filepath.Join(tree.Path, "tracked")); err != nil || string(data) != "unstaged\n" {
		t.Fatal("inspection changed the file", err)
	}

	git("add", "-A")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Commit tested files")
	committed := inspectChanges(t, f.service, result.RequestID, false)
	if committed.Test.Match != "verified" || committed.FinishMatch != "verified" {
		t.Fatalf("committing the tested files invalidated evidence: test %s, finish %s", committed.Test.Match, committed.FinishMatch)
	}
	if want := git("rev-parse", "HEAD^{tree}"); test.Revision.Tree != want {
		t.Fatalf("tested tree %q, committed tree %q", test.Revision.Tree, want)
	}

	write("untracked\nfile", "later edit")
	later := inspectChanges(t, f.service, result.RequestID, false)
	if later.Test.Match != "stale" || later.FinishMatch != "stale" || later.Test.Result != "passed" ||
		later.Worktree.Revision.Head != committed.Worktree.Revision.Head || later.Worktree.Revision.Changes == changes.Revision.Changes ||
		later.Worktree.Committed.Patch != "" || later.Worktree.Staged.Patch != "" || later.Worktree.Staged.Truncated || later.Worktree.Unstaged.Patch != "" {
		t.Fatalf("edit at same HEAD: %+v", later)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	bundle, err := f.service.WaitAnyBundle(ctx, "owner", "", 0)
	replies := bundle.Statuses
	if err != nil || len(replies) != 1 || replies[0].RequestID != result.RequestID || replies[0].ResultRead {
		t.Fatalf("inspection consumed reply: %+v, %v", replies, err)
	}
	restored := restartService(t, f.service.stateDir)
	saved := inspectChanges(t, restored, result.RequestID, false)
	if saved.Test == nil || saved.Test.Match != "stale" || saved.Test.Revision != test.Revision || saved.FinishedRevision != result.FinishedRevision {
		t.Fatalf("restored evidence: %+v", saved)
	}
}

func TestLegacyTestEvidenceMatchesByHeadAndChanges(t *testing.T) {
	t.Parallel()
	var test TestEvidence
	if err := json.Unmarshal([]byte(`{"command":"go test","result":"passed","revision":{"head":"old","changes":"dirty"}}`), &test); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		current RequestRevision
		want    string
	}{
		{RequestRevision{Head: "old", Changes: "dirty", Tree: "tree"}, "verified"},
		{RequestRevision{Head: "old", Tree: "tree"}, "stale"},
		{RequestRevision{Head: "new", Changes: "dirty", Tree: "tree"}, "stale"},
		{RequestRevision{Head: "old", Changes: "dirty", Unavailable: true}, "unverified"},
	} {
		if got := test.MatchRevision(tt.current); got != tt.want {
			t.Errorf("legacy test on %+v: got %s, want %s", tt.current, got, tt.want)
		}
	}
}

func TestRequestChangesKeepTestSeparateFromLaterWorkInTheSameRequest(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	code := 1
	f.testEvent(toolRunning, "go test ./...", nil)
	f.testEvent(failed, "go test ./...", &code)
	if err := os.WriteFile(filepath.Join(tree.Path, "fix"), []byte("untested fix"), 0600); err != nil {
		t.Fatal(err)
	}

	result := finishChangesFixture(t, f)
	review := inspectChanges(t, f.service, result.RequestID, false)
	if review.Test == nil || review.Test.Match != "stale" || review.Test.Result != "failed" || review.FinishMatch != "verified" {
		t.Fatalf("edit after test, before reply: %+v", review)
	}
}

func TestRequestChangesNeverPromoteACompletionOnlyEventToVerified(t *testing.T) {
	t.Parallel()
	f, _ := startChangesFixture(t)
	code := 0
	f.testEvent(completed, "go test ./...", &code)
	result := finishChangesFixture(t, f)
	review := inspectChanges(t, f.service, result.RequestID, false)
	if review.Test == nil || review.Test.Match != "unverified" || review.Test.Result != "passed" || review.FinishMatch != "verified" {
		t.Fatalf("missing test start: %+v", review)
	}
}

func TestRequestChangesCannotVerifySwiftTestThatSkippedBuilding(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	f.testEvent(toolRunning, "swift test", nil)
	f.testEvent(completed, "swift test", new(int))
	if err := os.WriteFile(filepath.Join(tree.Path, "tracked"), []byte("source changed after build"), 0600); err != nil {
		t.Fatal(err)
	}

	const command = "swift test --skip-build"
	f.testEvent(toolRunning, command, nil)
	f.testEvent(completed, command, new(int))
	result := finishChangesFixture(t, f)
	review := inspectChanges(t, f.service, result.RequestID, false)

	test := review.Test
	if test == nil || test.Command != command || test.Result != "passed" || test.Match != "unverified" ||
		test.Revision.Head != "" || review.FinishMatch != "verified" {
		t.Fatalf("prebuilt test after source edit: %+v", review)
	}
}

func TestRequestChangesWithholdVerificationWhenTestSpansAnEdit(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	f.testEvent(toolRunning, "go test ./...", nil)
	if err := os.WriteFile(filepath.Join(tree.Path, "edited"), []byte("during test"), 0600); err != nil {
		t.Fatal(err)
	}
	code := 1
	f.testEvent(failed, "go test ./...", &code)
	result := finishChangesFixture(t, f)
	review := inspectChanges(t, f.service, result.RequestID, false)
	if review.Test == nil || review.Test.Match != "unverified" || review.Test.Result != "failed" || review.FinishMatch != "verified" {
		t.Fatalf("changed during test: %+v", review)
	}
}

func TestRequestChangesWithholdVerificationWhenInspectionSpansAnEdit(t *testing.T) {
	f, tree := startChangesFixture(t)
	zero := 0
	f.testEvent(toolRunning, "make test", nil)
	f.testEvent(completed, "make test", &zero)
	result := finishChangesFixture(t, f)
	f.service.mu.Lock()
	f.service.requests[result.RequestID].request.Review = &Review{Status: "clean", Revision: result.FinishedRevision}
	f.service.mu.Unlock()

	// Change the checkout at the first diff, between the two revision reads.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	const script = "#!/bin/sh\nfor arg do\n if [ \"$arg\" = diff ]; then echo change > \"$EDIT_FILE\"; break; fi\ndone\nexec \"$REAL_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("EDIT_FILE", filepath.Join(tree.Path, "concurrent"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	review := inspectChanges(t, f.service, result.RequestID, false)
	if !strings.Contains(review.Worktree.Unavailable, "changed during inspection") || review.Test.Match != "unverified" ||
		review.FinishMatch != "unverified" || review.ReviewMatch != "unverified" || review.Review.Status != "clean" {
		t.Fatalf("concurrent change: %+v", review)
	}
}

func TestRequestChangesSelectHistoryOnlyThroughRequestedTurn(t *testing.T) {
	t.Parallel()
	code := 0
	one := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "one"}, Sequence: 1, Status: completed, StartedAt: time.Now(), Revision: RequestRevision{Head: "start"},
		ToolGroups: []ToolGroup{{Kind: "exec", Call: "make test", TurnID: "turn", ItemID: "old", ExitCode: &code, Status: completed}}}
	two := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "two"}, Sequence: 2, Status: completed, Reply: "I ran go test and it passed."}
	three := Request{Receipt: Receipt{WorkerID: "worker", RequestID: "three"}, Sequence: 3, Status: completed,
		ToolGroups: []ToolGroup{{Kind: "exec", Call: "pytest && echo done", ItemID: "new", ExitCode: &code, Status: completed}}}
	w := &workerRun{worker: Worker{ID: "worker", RequestIDs: []string{"one", "two", "three"}}}
	s := &Service{requestState: requestState{requests: map[string]*requestRun{"one": {request: one}, "two": {request: two}, "three": {request: three}}, workers: []*workerRun{w}}}
	review := inspectChanges(t, s, "two", false)
	if review.Acceptance.Ready || !slices.Contains(review.Acceptance.Blockers, "worker role unavailable") || len(review.Acceptance.Blockers) != 1 {
		t.Fatalf("history without a role: %+v", review.Acceptance)
	}
	if review.Test.RequestID != "one" || review.Test.Command != "make test" || review.Test.Result != "passed" || review.Test.Match != "unverified" ||
		!review.Test.RequestStartedAt.Equal(one.StartedAt) || review.Test.Revision.Head != "" || review.Worktree.Unavailable != "No assigned worktree" {
		t.Fatalf("historical test: %+v", review)
	}
	if last := inspectChanges(t, s, "three", false).Test; last.RequestID != "three" || last.Result != "unavailable" {
		t.Fatalf("compound command: %+v", last)
	}
	if _, err := s.InspectRequestChanges(t.Context(), "unknown", false); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("unknown request: %v", err)
	}
	w.worker.Worktree = &Worktree{Path: filepath.Join(t.TempDir(), "missing"), Branch: "assigned"}
	if got := inspectChanges(t, s, "one", false); !strings.Contains(got.Worktree.Unavailable, "unavailable") || got.Test.Match != "unverified" {
		t.Fatalf("missing tree: %+v", got)
	}
	w.worker.WorktreeRemoved = true
	if got := inspectChanges(t, s, "one", false); !strings.Contains(got.Worktree.Unavailable, "removed") {
		t.Fatalf("removed tree: %+v", got)
	}
}

func TestRequestChangesVerifyAnEmptyUninitializedSubmodule(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	source := initStartupTestRepository(t)
	for _, args := range [][]string{
		{"-c", "protocol.file.allow=always", "submodule", "add", source, "module"},
		{"submodule", "deinit", "-f", "--", "module"},
	} {
		if _, err := gitOutput(t.Context(), tree.Path, args...); err != nil {
			t.Fatal(err)
		}
	}

	zero := 0
	f.testEvent(toolRunning, "go test ./...", nil)
	f.testEvent(completed, "go test ./...", &zero)
	result := finishChangesFixture(t, f)
	changes := inspectChanges(t, f.service, result.RequestID, false)
	want, err := gitOutput(t.Context(), tree.Path, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	if changes.Test == nil || changes.Test.Match != "verified" || changes.FinishMatch != "verified" || result.FinishedRevision.Tree != want {
		t.Fatalf("uninitialized submodule: test %+v, finish %s, tree %q, want %q", changes.Test, changes.FinishMatch, result.FinishedRevision.Tree, want)
	}

	if err := os.WriteFile(filepath.Join(tree.Path, "module", "new-file"), []byte("local contents"), 0600); err != nil {
		t.Fatal(err)
	}
	changes = inspectChanges(t, f.service, result.RequestID, false)
	if changes.FinishMatch != "unverified" {
		t.Fatalf("nonempty uninitialized submodule: finish %s", changes.FinishMatch)
	}
}

func TestChangesExplainAnUncheckedIndexWithoutLeakingPaths(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	const name = "token=fixture-secret"
	if err := os.WriteFile(filepath.Join(tree.Path, name), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, tree.Path, "add", name)
	gitFixture(t, tree.Path, "update-index", "--skip-worktree", name)
	result := finishChangesFixture(t, f)
	changes := inspectChanges(t, f.service, result.RequestID, true)
	if changes.FinishMatch != "unverified" {
		t.Fatalf("unchecked entry: finish %s", changes.FinishMatch)
	}
	for _, revision := range []RequestRevision{changes.FinishedRevision, changes.Worktree.Revision} {
		if !revision.TreeUnavailable || !strings.Contains(revision.TreeError, "unchecked") ||
			strings.Contains(revision.TreeError, tree.Path) || strings.Contains(revision.TreeError, "fixture-secret") {
			t.Errorf("unsafe or missing tree diagnostic: %+v", revision)
		}
	}
	gitFixture(t, tree.Path, "update-index", "--no-skip-worktree", name)
	changes = inspectChanges(t, f.service, result.RequestID, true)
	if changes.FinishMatch != "unverified" || changes.FinishedRevision.TreeError == "" ||
		changes.Worktree.Revision.TreeError != "" || changes.Worktree.Revision.Tree == "" {
		t.Errorf("repair changed the historical result: %+v", changes)
	}
}

func TestChangesExplainAnUnverifiableInitializedSubmodule(t *testing.T) {
	t.Parallel()
	f, tree := startWriterWithGitlink(t)
	result := finishChangesFixture(t, f)
	// Initialize after completion so the service inspects the module before quarantine.
	gitFixture(t, tree.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	module := filepath.Join(tree.Path, "libs/module")
	const name = "token=fixture-secret"
	if err := os.WriteFile(filepath.Join(module, name), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		changes := inspectChanges(t, f.service, result.RequestID, true)
		revision := changes.Worktree.Revision
		if changes.FinishMatch != "unverified" || !revision.TreeUnavailable || revision.Changes == "" ||
			!strings.Contains(revision.TreeError, want) || strings.Contains(revision.TreeError, tree.Path) ||
			strings.Contains(revision.TreeError, "fixture-secret") {
			t.Errorf("finish %s, revision %+v, want safe %q diagnostic", changes.FinishMatch, revision, want)
		}
	}
	check("differs from")
	gitFixture(t, module, "add", name)
	gitFixture(t, module, "update-index", "--skip-worktree", name)
	check("unchecked")
}
