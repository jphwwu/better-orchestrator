package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// failingBackend runs one request that fails once the test releases it, the
// way a runtime fails after a provider error or a denied operation. The test
// changes the worktree between entered and release.
type failingBackend struct {
	entered chan struct{}
	release chan struct{}
	session worker.Session
	err     error
}

func (failingBackend) PreparesAtStart() bool { return false }

func (failingBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b failingBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	req.PromptSent()
	close(b.entered)
	<-b.release
	return b.session, "Partial work.", b.err
}

// failingSession is a session of a failed request: reusable like OpenCode's
// after a denied operation, or ended like one that lost its connection. A
// set endErr is what EndWorkerProcesses reports.
type failingSession struct {
	shutdownSession
	endErr error
}

func (s failingSession) EndWorkerProcesses() error { return s.endErr }

func startFailingWriter(t *testing.T, input StartInput, session worker.Session) (*cancelFixture, *Worktree) {
	t.Helper()
	backend := failingBackend{
		entered: make(chan struct{}), release: make(chan struct{}), session: session,
		err: errors.New("OpenCode stopped the request after a denied operation"),
	}
	f := startFixtureWithBackend(t, input, backend, backend.entered, backend.release)
	var tree *Worktree
	if input.Role == writing {
		tree = f.service.Snapshot().Workers[0].Worktree
		gitFixture(t, tree.Path, "config", "--local", "user.name", "Fixture")
		gitFixture(t, tree.Path, "config", "user.email", "fixture@example.invalid")
	}
	return f, tree
}

func writerInput(mode worker.CommitMode) StartInput {
	return StartInput{Task: "Write code.", Role: writing, Commit: mode, Name: "draft 'worker'"}
}

func TestFailedWriterSavesItsPartialWorkAsAWIPCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		session worker.Session
	}{
		{"session kept", failingSession{shutdownSession{reusable: true}, nil}},
		{"session ended", failingSession{shutdownSession{}, nil}},
		{"no session", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tree := startFailingWriter(t, writerInput(worker.CommitAuto), tc.session)
			before := gitFixture(t, tree.Path, "rev-parse", "HEAD")
			writeWIPFile(t, tree, "tracked.txt", "partial")
			writeWIPFile(t, tree, "untracked.txt", "new")

			status := f.finish()

			head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
			if status.Status != failed || head == before {
				t.Fatalf("status = %s, HEAD = %s (before %s), want a failed request with a new commit", status.Status, head, before)
			}
			if report := wipReport(t, status.CoordinatorResult(false)); report.Commit != head || report.Message != "" {
				t.Errorf("status = %+v, want wip_commit %s", report, head)
			}
			if report := wipReport(t, f.recorded()); report.Commit != head {
				t.Errorf("recorded request = %+v, want wip_commit %s", report, head)
			}
			if subject := gitFixture(t, tree.Path, "log", "-1", "--format=%s"); subject != "WIP: draft 'worker' (failed)" {
				t.Errorf("commit message = %q", subject)
			}
			if parent := gitFixture(t, tree.Path, "rev-parse", "HEAD^"); parent != before {
				t.Errorf("WIP parent = %s, want %s", parent, before)
			}
			if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "" {
				t.Errorf("worktree status = %q, want clean", got)
			}
		})
	}
}

func TestFailedWriterWithoutChangesMakesNoCommit(t *testing.T) {
	t.Parallel()
	f, tree := startFailingWriter(t, writerInput(worker.CommitAuto), failingSession{shutdownSession{reusable: true}, nil})
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")

	status := f.finish()

	if report := wipReport(t, status.CoordinatorResult(false)); status.Status != failed || report != (cancelWIPReport{}) ||
		gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Errorf("status = %s %+v, want a failed request without a WIP commit", status.Status, report)
	}
}

func TestFailedWriterWithCommitNeverKeepsItsFilesUncommitted(t *testing.T) {
	t.Parallel()
	f, tree := startFailingWriter(t, writerInput(worker.CommitNever), failingSession{shutdownSession{reusable: true}, nil})
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "untracked.txt", "partial")

	status := f.finish()

	if report := wipReport(t, status.CoordinatorResult(false)); status.Status != failed || report != (cancelWIPReport{}) ||
		gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Errorf("status = %s %+v, want a failed request without a WIP commit", status.Status, report)
	}
	if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "?? untracked.txt" {
		t.Errorf("worktree status = %q", got)
	}
}

func TestFailedReadOnlyWorkerHasNoWIPStep(t *testing.T) {
	t.Parallel()
	f, _ := startFailingWriter(t, StartInput{Task: "Review the code."}, failingSession{shutdownSession{reusable: true}, nil})

	status := f.finish()

	if report := wipReport(t, status.CoordinatorResult(false)); status.Status != failed || report != (cancelWIPReport{}) {
		t.Errorf("status = %s %+v, want a failed request without a WIP message", status.Status, report)
	}
}

func TestFailedWriterWhoseProcessesWereNotConfirmedEndedGetsNoWIPCommit(t *testing.T) {
	t.Parallel()
	session := failingSession{shutdownSession{reusable: true}, errors.New("process scan incomplete")}
	f, tree := startFailingWriter(t, writerInput(worker.CommitAuto), session)
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "untracked.txt", "partial")

	status := f.finish()

	report := wipReport(t, status.CoordinatorResult(false))
	if status.Status != failed || report.Commit != "" ||
		!strings.Contains(report.Message, "could not confirm that every process of the worker ended") {
		t.Errorf("status = %s %+v, want no commit and the reason", status.Status, report)
	}
	if gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Error("a commit was made although a process of the worker may still change the worktree")
	}
}

func TestFailedWriterLeavesAMergeInProgress(t *testing.T) {
	t.Parallel()
	f, tree := startFailingWriter(t, writerInput(worker.CommitAuto), failingSession{shutdownSession{reusable: true}, nil})
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(tree.GitDir, "MERGE_HEAD"), []byte(head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	status := f.finish()

	report := wipReport(t, status.CoordinatorResult(false))
	if report.Commit != "" || !strings.Contains(report.Message, "merge was left in progress") {
		t.Errorf("status = %+v, want a message about the merge", report)
	}
}

func TestWIPSubjectNamesWhyTheCommitWasMade(t *testing.T) {
	t.Parallel()
	w := Worker{WorkerIdentity: WorkerIdentity{Name: "draft  'worker'"}}
	for reason, want := range map[wipReason]string{
		wipCanceled:  "WIP: draft 'worker' (canceled)",
		wipFailed:    "WIP: draft 'worker' (failed)",
		wipRestarted: "WIP: draft 'worker' (restarted)",
	} {
		if got := w.wipSubject(reason); got != want {
			t.Errorf("wipSubject(%s) = %q, want %q", reason, got, want)
		}
	}
}
