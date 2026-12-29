package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

type jointCheckFixture struct {
	t              *testing.T
	repo, base     string
	changes        []RequestChanges
	scratch        string
	runs, captures int
}

func newJointCheckFixture(t *testing.T, conflict bool) *jointCheckFixture {
	t.Helper()
	f := &jointCheckFixture{t: t, repo: t.TempDir(), scratch: filepath.Join(t.TempDir(), "scratch")}
	f.git(f.repo, "init", "--quiet", "--initial-branch=main", "--template=")
	f.write(f.repo, "shared", "base\n")
	f.git(f.repo, "add", "shared")
	f.commit(f.repo, "base")
	f.base = f.git(f.repo, "rev-parse", "HEAD")
	for i, file := range []string{"alpha", "beta", "unselected"} {
		path := filepath.Join(t.TempDir(), file)
		branch := "writer-" + file
		f.git(f.repo, "worktree", "add", "--quiet", "-b", branch, path, f.base)
		if conflict {
			f.write(path, "shared", file+"\n")
		} else {
			f.write(path, file, file+"\n")
		}
		f.git(path, "add", "--all")
		f.commit(path, file)
		if i == 2 {
			continue
		}
		revision := checkoutRevision(t.Context(), path)
		worktree := WorktreeChanges{Path: path, Branch: branch, CurrentBranch: branch, BaseCommit: f.base, Revision: revision}
		change := RequestChanges{WorkerID: branch, RequestID: "request-" + file, RequestStatus: completed,
			Worktree: worktree, FinishedRevision: revision, Acceptance: Acceptance{Ready: true, CheckMatch: "verified", NextAction: "Inspect."},
			Check: &CheckRun{Status: checkPassed, Revision: revision, Commands: []CheckCommandResult{{Command: "test -f " + file}}}}
		if i == 0 {
			change.RequestID = "request-alpha-after-requirements-change"
			change.Acceptance.ReviewRequired, change.Acceptance.ReviewVerified = true, true
			change.Review = &Review{WriterRequestID: change.RequestID, Revision: revision, BaseCommit: f.base, Status: reviewClean,
				ReviewerWorkerID: "reviewer", ReviewerRequestID: "review-request", Reviewers: []ReviewerResult{{WorkerID: "reviewer", RequestID: "review-request", Status: reviewClean}}}
		}
		f.changes = append(f.changes, change)
	}
	return f
}

func (f *jointCheckFixture) write(dir, file, contents string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *jointCheckFixture) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := jointGit(f.t.Context(), dir, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *jointCheckFixture) commit(dir, message string) {
	f.git(dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", message)
}

func (f *jointCheckFixture) inspect(context.Context) ([]RequestChanges, error) {
	f.captures++
	changes := slices.Clone(f.changes)
	for i := range changes {
		change := &changes[i]
		change.Worktree.Revision = checkoutRevision(f.t.Context(), change.Worktree.Path)
		if change.FinishedRevision.exactMatch(change.Worktree.Revision) != "verified" {
			change.Acceptance = Acceptance{Blockers: []string{"writer revision changed"}, NextAction: "Inspect the current writer."}
		}
	}
	return changes, nil
}

func (f *jointCheckFixture) run(ctx context.Context, runner func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error)) (JointCheckReport, error) {
	f.t.Helper()
	registrations := func() []string {
		lines := strings.Split(f.git(f.repo, "worktree", "list", "--porcelain"), "\n")
		return slices.DeleteFunc(lines, func(line string) bool { return strings.HasPrefix(line, "HEAD ") })
	}
	beforeWorktrees := registrations()
	beforeRefs := f.git(f.repo, "show-ref")
	input := JointCheckInput{Repository: f.repo, Inspect: f.inspect, Run: func(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
		f.runs++
		if host.Worktree != filepath.Join(f.scratch, "checkout") || len(host.ReadPaths)+len(host.LocalhostPorts) != 0 || host.EnvFile != "" || host.CommonGitDir != "" {
			f.t.Fatalf("unexpected sandbox scope: %+v", host)
		}
		for _, forbidden := range []string{"unselected", ".git/objects/info/alternates"} {
			if _, err := os.Lstat(filepath.Join(host.Worktree, forbidden)); !errors.Is(err, os.ErrNotExist) {
				f.t.Fatalf("unexpected %s in the joint checkout: %v", forbidden, err)
			}
		}
		if runner == nil {
			f.t.Fatal("blocked check tried to run a command")
		}
		return runner(ctx, host)
	}}
	report, err := runJointCheck(ctx, input, func() (sandbox.HostDirs, error) {
		return sandbox.HostDirs{Root: f.scratch}, os.Mkdir(f.scratch, 0700)
	})
	if _, statErr := os.Stat(f.scratch); !errors.Is(statErr, os.ErrNotExist) {
		f.t.Fatalf("joint checkout was left behind: %v", statErr)
	}
	if after := registrations(); !slices.Equal(after, beforeWorktrees) {
		f.t.Fatalf("source worktree registrations changed:\n%s\n%s", beforeWorktrees, after)
	}
	if runner == nil && f.git(f.repo, "show-ref") != beforeRefs {
		f.t.Fatal("blocked check changed source refs")
	}
	return report, err
}

func runJointFixtureCommand(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", host.Command)
	cmd.Dir = host.Worktree
	out, err := cmd.CombinedOutput()
	result := sandbox.CommandRun{Stdout: string(out)}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.ExitCode, err = exit.ExitCode(), nil
	}
	return result, err
}

func TestJointCheckBindsSelectionAndLatestReviewWithoutWritingSource(t *testing.T) {
	f := newJointCheckFixture(t, false)
	refs := f.git(f.repo, "show-ref")
	index := make(map[string][]byte)
	for _, path := range []string{f.repo, f.changes[0].Worktree.Path, f.changes[1].Worktree.Path} {
		file := filepath.Join(f.git(path, "rev-parse", "--absolute-git-dir"), "index")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		index[file] = data
	}
	var expectedTree string
	report, err := f.run(t.Context(), func(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
		expectedTree = f.git(host.Worktree, "rev-parse", "HEAD^{tree}")
		return runJointFixtureCommand(ctx, host)
	})
	if err != nil || !report.ChecksPassed || report.CheckedAt.IsZero() || report.BaseCommit != f.base || report.BaseRef != "refs/heads/main" ||
		report.Tree == "" || report.Tree != expectedTree || !slices.Equal(report.Files, []string{"alpha", "beta"}) || f.runs != 2 || f.captures != 2 {
		t.Fatalf("joint report %+v, runs %d, captures %d: %v", report, f.runs, f.captures, err)
	}
	if report.ReadyForDecision || report.CombinedReview != nil || !strings.Contains(report.NextAction, "--reviewer-runtime") {
		t.Fatalf("individual review must leave the combined review outstanding: %+v", report)
	}
	if len(report.Writers) != 2 || report.Writers[0].RequestID != f.changes[0].RequestID ||
		report.Writers[0].Review == nil || report.Writers[0].Review.ReviewerRequestID != "review-request" ||
		report.Writers[1].Review != nil || !strings.Contains(report.ReviewCoverage, "combined tree unreviewed") {
		t.Fatalf("review coverage and identity: %+v", report)
	}
	for i, file := range []string{"alpha", "beta"} {
		writer := report.Writers[i]
		if !slices.Equal(writer.Files, []string{file}) || writer.Revision != f.changes[i].FinishedRevision || len(writer.Results) != 1 || writer.Results[0].Failed() {
			t.Fatalf("writer %d: %+v", i, writer)
		}
	}
	if f.git(f.repo, "show-ref") != refs {
		t.Fatal("joint check changed a source ref")
	}
	for file, before := range index {
		after, err := os.ReadFile(file)
		if err != nil || !slices.Equal(after, before) {
			t.Fatalf("joint check changed index %s: %v", file, err)
		}
	}
}

func TestJointCheckFailsOnInteractionDespitePassingWriterChecks(t *testing.T) {
	f := newJointCheckFixture(t, false)
	f.changes[0].Check.Commands[0].Command = "test ! -f alpha || test ! -f beta"
	for _, change := range f.changes {
		result, err := runJointFixtureCommand(t.Context(), sandbox.HostCommand{Worktree: change.Worktree.Path, Command: change.Check.Commands[0].Command})
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("individual fixture did not pass: %+v, %v", result, err)
		}
	}
	report, err := f.run(t.Context(), runJointFixtureCommand)
	if err == nil || report.ChecksPassed || report.Tree == "" || f.runs != 1 || len(report.Writers[0].Results) != 1 ||
		report.Writers[0].Results[0].ExitCode != 1 || !strings.Contains(report.Blocker, f.changes[0].RequestID) {
		t.Fatalf("failed interaction: %+v, runs %d, %v", report, f.runs, err)
	}
}

func TestJointCheckReproducesCleanCRLFCheckouts(t *testing.T) {
	f := newJointCheckFixture(t, false)
	f.git(f.repo, "config", "core.autocrlf", "true")
	// checkout-index can keep an index-matching file even with --force.
	// Recreate the fixture files so the conversion actually takes place.
	convert := func(path string) {
		t.Helper()
		for _, file := range strings.Split(f.git(path, "ls-files"), "\n") {
			if err := os.Remove(filepath.Join(path, file)); err != nil {
				t.Fatal(err)
			}
		}
		f.git(path, "checkout-index", "-u", "--all")
		if data, err := os.ReadFile(filepath.Join(path, "shared")); err != nil || string(data) != "base\r\n" {
			t.Fatalf("fixture did not use CRLF: %q, %v", data, err)
		}
	}
	convert(f.repo)
	for i := range f.changes {
		change := &f.changes[i]
		path := change.Worktree.Path
		convert(path)
		revision := checkoutRevision(t.Context(), path)
		if !revision.canMatch() || revision.Changes != "" || revision.Tree == f.git(path, "rev-parse", "HEAD^{tree}") {
			t.Fatalf("fixture did not produce a clean converted checkout: %+v", revision)
		}
		change.Worktree.Revision, change.FinishedRevision, change.Check.Revision = revision, revision, revision
		if change.Review != nil {
			change.Review.Revision = revision
		}
	}
	report, err := f.run(t.Context(), func(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
		for _, file := range []string{"shared", "alpha", "beta"} {
			data, err := os.ReadFile(filepath.Join(host.Worktree, file))
			if err != nil || !strings.HasSuffix(string(data), "\r\n") {
				t.Fatalf("combined file %s lost CRLF conversion: %q, %v", file, data, err)
			}
		}
		return runJointFixtureCommand(ctx, host)
	})
	if err != nil || !report.ChecksPassed || f.runs != 2 {
		t.Fatalf("joint check rejected reproducible CRLF: %+v, %v", report, err)
	}
}

func TestJointCheckExplainsUnverifiableFilteredCheckout(t *testing.T) {
	f := newJointCheckFixture(t, false)
	f.write(f.repo, ".gitattributes", "shared filter=lfs\n")
	f.git(f.repo, "add", ".gitattributes")
	f.commit(f.repo, "configure a filter")
	f.write(f.repo, "shared", "materialized file with different bytes\n")

	report, err := f.run(t.Context(), nil)
	if err == nil || !strings.Contains(report.Blocker, `Git filter "lfs" for "shared"`) || f.runs != 0 {
		t.Fatalf("filtered checkout did not fail before running commands: %+v, %v", report, err)
	}
}

func TestJointCheckBlocksConflictDirtyBaseAndMissingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, reason, action string
		conflict             bool
		edit                 func(*jointCheckFixture)
	}{
		{name: "conflict", reason: `joint merge conflicts in ["shared"]`, action: "Resolve the named conflict", conflict: true},
		{name: "dirty target", reason: "is dirty", action: "Use a clean checkout", edit: func(f *jointCheckFixture) { f.write(f.repo, "dirty", "dirt") }},
		{name: "dirty writer", reason: "writer revision changed", action: "Inspect the current writer", edit: func(f *jointCheckFixture) {
			f.write(f.changes[0].Worktree.Path, "dirty", "dirt")
		}},
		{name: "moved base", reason: "differs from target", action: "writers checked against its current base", edit: func(f *jointCheckFixture) {
			f.write(f.repo, "shared", "new base\n")
			f.git(f.repo, "add", "shared")
			f.commit(f.repo, "move target")
		}},
		{name: "missing check", reason: "passing check", action: "Inspect changes for writer writer-beta, request request-beta", edit: func(f *jointCheckFixture) { f.changes[1].Check = nil }},
		{name: "missing any review", reason: "no selected writer", action: "independent review of writer writer-alpha, current request request-alpha-after-requirements-change", edit: func(f *jointCheckFixture) {
			f.changes[0].Review = nil
			f.changes[0].Acceptance.ReviewRequired, f.changes[0].Acceptance.ReviewVerified = false, false
		}},
		{name: "review of prior requirements", reason: "independent review is stale", action: "current request request-alpha-after-requirements-change", edit: func(f *jointCheckFixture) {
			f.changes[0].Review.WriterRequestID = "prior-request"
		}},
		{name: "review of prior revision", reason: "independent review is stale", action: "current request request-alpha-after-requirements-change", edit: func(f *jointCheckFixture) {
			f.changes[0].Review.Revision.Head = f.base
		}},
		{name: "required review pending", reason: "review pending", action: "Wait for the independent review", edit: func(f *jointCheckFixture) {
			f.changes[0].Acceptance.Ready = false
			f.changes[0].Acceptance.Blockers = []string{"review pending"}
			f.changes[0].Acceptance.NextAction = "Wait for the independent review and inspect again."
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJointCheckFixture(t, tc.conflict)
			if tc.edit != nil {
				tc.edit(f)
			}
			report, err := f.run(t.Context(), nil)
			if err == nil || report.ChecksPassed || report.ReadyForDecision || !strings.Contains(report.Blocker, tc.reason) ||
				!strings.Contains(report.NextAction, tc.action) || f.runs != 0 {
				t.Fatalf("blocked check: %+v, runs %d, %v", report, f.runs, err)
			}
		})
	}
}

func TestJointCheckReportsCheckRunnerFailure(t *testing.T) {
	f := newJointCheckFixture(t, false)
	runnerErr := errors.New("fixture could not reserve a heavy slot")
	report, err := f.run(t.Context(), func(context.Context, sandbox.HostCommand) (sandbox.CommandRun, error) {
		return sandbox.CommandRun{}, runnerErr
	})
	if !errors.Is(err, runnerErr) || report.ReadyForDecision || report.ChecksPassed || f.runs != 1 ||
		!strings.Contains(report.Blocker, runnerErr.Error()) || !strings.Contains(report.NextAction, "check runner error") {
		t.Fatalf("check runner error: %+v, runs %d, %v", report, f.runs, err)
	}
}

func TestJointCheckRevalidatesAfterChecksAndCleansUpOnCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		edit         func(*jointCheckFixture, context.CancelFunc, sandbox.HostCommand)
	}{
		{name: "moved writer", reason: "writer revision changed", edit: func(f *jointCheckFixture, _ context.CancelFunc, _ sandbox.HostCommand) {
			path := f.changes[0].Worktree.Path
			f.git(path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "move writer")
		}},
		{name: "new writer request", reason: "changed during joint-check", edit: func(f *jointCheckFixture, _ context.CancelFunc, _ sandbox.HostCommand) {
			f.changes[1].RequestID = "updated-requirements"
		}},
		{name: "moved target", reason: "changed from", edit: func(f *jointCheckFixture, _ context.CancelFunc, _ sandbox.HostCommand) {
			f.write(f.repo, "shared", "new base\n")
			f.git(f.repo, "add", "shared")
			f.commit(f.repo, "move target")
		}},
		{name: "changed checkout", reason: "changed the tested checkout", edit: func(f *jointCheckFixture, _ context.CancelFunc, host sandbox.HostCommand) {
			f.write(host.Worktree, "shared", "changed by check\n")
		}},
		{name: "canceled", reason: "context canceled", edit: func(_ *jointCheckFixture, cancel context.CancelFunc, _ sandbox.HostCommand) { cancel() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJointCheckFixture(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			report, err := f.run(ctx, func(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
				if f.runs == 1 {
					tc.edit(f, cancel, host)
				}
				return sandbox.CommandRun{}, nil
			})
			if err == nil || report.ChecksPassed || report.Tree == "" || !strings.Contains(report.Blocker, tc.reason) || f.runs == 0 ||
				report.Writers[0].Revision != f.changes[0].FinishedRevision {
				t.Fatalf("stale or canceled check: %+v, runs %d, %v", report, f.runs, err)
			}
		})
	}
}
