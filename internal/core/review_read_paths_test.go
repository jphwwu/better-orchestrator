package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestIndependentReviewInheritsWriterReadPaths(t *testing.T) {
	for _, runtime := range []Runtime{RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			spec := reviewTestReadPath(t, home)
			link := filepath.Join(home, "linked-spec")
			if err := os.Symlink(spec, link); err != nil {
				t.Fatal(err)
			}

			f := newReadPathReview(t, runtime, link)
			f.start(nil)
			check := func(turn worker.Request, requestID string) {
				t.Helper()
				if got := turn.Descriptor.ReadDirectories; !slices.Equal(got, []string{spec}) || turn.Descriptor.Role != worker.ReadOnly {
					t.Errorf("runtime read directories = %q, role = %s; want %q, read-only", got, turn.Descriptor.Role, spec)
				}
				if !strings.Contains(turn.Task, spec) {
					t.Errorf("review task does not name its read path: %s", turn.Task)
				}
				if status, err := f.Status(requestID); err != nil || !slices.Equal(status.ReadPaths, []string{spec}) {
					t.Errorf("status read paths = %q, %v; want %q", status.ReadPaths, err, spec)
				}
			}

			check(f.turn(f.reviewer), f.original.Review.ReviewerRequestID)
			f.reviewer.reply <- actionableVerdict
			reviewed := f.wait(f.original.Review.ReviewerRequestID)
			check(f.turn(f.reviewer), reviewed.Review.Verification.RequestID)
			f.reviewer.reply <- singleDecision(reviewed.Review.Findings[0].ID, "refuted")
			if verified := f.wait(reviewed.Review.Verification.RequestID); verified.Review.Status != cleanAfterVerification {
				t.Fatalf("verified review = %+v", verified.Review)
			}
		})
	}
}

func TestIndependentReviewRefusesReadPathReplacedBySecretStoreLink(t *testing.T) {
	spec, replace := readPathWithSecretStore(t)
	f := newReadPathReview(t, RuntimeOpenCode, spec)
	f.start(func() {
		if err := replace(); err != nil {
			t.Fatal(err)
		}
	})
	f.reviewer.reply <- `{"verdict":"clean"}`
	reviewerID := f.original.Review.ReviewerRequestID
	f.wait(reviewerID)

	status, err := f.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	review := status.Review
	if review.Status != reviewIncomplete || !strings.Contains(review.Reason, spec) ||
		!strings.Contains(review.Reason, "refused") || !strings.Contains(review.Reason, "dot directory ~/.ssh") {
		t.Fatalf("review = %+v; want an incomplete review naming the refused read path and rule", review)
	}
	if status, err := f.Status(reviewerID); err != nil || len(status.ReadPaths) != 0 {
		t.Errorf("refused reviewer status read paths = %q, %v; want no granted paths", status.ReadPaths, err)
	}

	select {
	case <-f.reviewer.started:
		t.Fatal("reviewer ran with a refused read path")
	default:
	}
}

func TestVerifierRefusesReadPathReplacedAfterReviewerTurn(t *testing.T) {
	spec, replace := readPathWithSecretStore(t)
	f := newReadPathReview(t, RuntimeOpenCode, spec)
	// Swap the path when the reviewer has returned its verdict and the
	// service ends its processes, before the verifier can start.
	f.backend.afterFindings = replace
	f.start(nil)
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict

	reviewed := f.wait(f.original.Review.ReviewerRequestID)
	if reviewed.Review.Verification == nil {
		t.Fatalf("reviewer did not start verification: %+v", reviewed.Review)
	}
	verification := f.wait(reviewed.Review.Verification.RequestID).Review.Verification
	if verification == nil || verification.Status != reviewIncomplete || !strings.Contains(verification.Reason, spec) {
		t.Fatalf("verification = %+v, want an incomplete result naming %q", verification, spec)
	}
}

func TestReviewWithoutReadPathsKeepsSnapshotOnlyPrompt(t *testing.T) {
	f := newReadPathReview(t, RuntimeOpenCode, "")
	f.start(nil)

	turn := f.turn(f.reviewer)
	if !strings.Contains(turn.Task, "Review only this snapshot.") {
		t.Fatalf("reviewer task lost the snapshot-only instruction: %s", turn.Task)
	}
}

func TestCodexReviewRunsWhenInheritedReadPathBecomesUnsafe(t *testing.T) {
	spec, replace := readPathWithSecretStore(t)
	f := newReadPathReview(t, RuntimeCodex, spec)
	f.start(func() {
		if err := replace(); err != nil {
			t.Fatal(err)
		}
	})
	f.reviewer.reply <- `{"verdict":"clean"}`

	if reviewed := f.wait(f.original.Review.ReviewerRequestID); reviewed.Review.Status != reviewClean {
		t.Fatalf("Codex review = %+v, want a clean verdict", reviewed.Review)
	}
}

func TestReviewerPromptLimitsReadPathsExceptForCodex(t *testing.T) {
	for runtime, limited := range map[Runtime]bool{RuntimeOpenCode: true, RuntimeCodex: false} {
		t.Run(string(runtime), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			spec := reviewTestReadPath(t, home)
			f := newReadPathReview(t, runtime, spec)
			f.start(nil)

			task := f.turn(f.reviewer).Task
			if !strings.Contains(task, "- "+spec+"\n") {
				t.Errorf("reviewer task lacks the read path list:\n%s", task)
			}
			if got := strings.Contains(task, "not readable"); got != limited {
				t.Errorf("reviewer task has the limit sentence = %t, want %t:\n%s", got, limited, task)
			}
		})
	}
}

func TestCorrectionWriterKeepsItsReadPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	spec := reviewTestReadPath(t, home)
	f := newReadPathReview(t, RuntimeOpenCode, spec)
	f.input.Reviewer.VerifyFindings = nil
	f.input.Reviewer.CorrectionRounds = 1
	f.start(nil)
	f.turn(f.reviewer)

	fix, id := f.fix()
	if got := fix.Descriptor.ReadDirectories; !slices.Equal(got, []string{spec}) || fix.Descriptor.Role != worker.Writing {
		t.Errorf("correction read directories = %q and role = %s, want %q and writing", got, fix.Descriptor.Role, spec)
	}
	if status, err := f.Status(id); err != nil || !slices.Equal(status.ReadPaths, []string{spec}) {
		t.Errorf("correction status read paths = %q, %v, want %q", status.ReadPaths, err, spec)
	}
}

func readPathWithSecretStore(t *testing.T) (string, func() error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	spec := reviewTestReadPath(t, home)
	secretStore := filepath.Join(home, ".ssh")
	if err := os.Mkdir(secretStore, 0700); err != nil {
		t.Fatal(err)
	}

	return spec, func() error {
		if err := os.Remove(spec); err != nil {
			return err
		}
		return os.Symlink(secretStore, spec)
	}
}

func reviewTestReadPath(t *testing.T, root string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	spec := filepath.Join(resolved, "spec")
	if err := os.Mkdir(spec, 0700); err != nil {
		t.Fatal(err)
	}
	return spec
}

type readPathReviewFixture struct {
	*correctionFixture
	backend *preparingReadPathReviewer
}

func newReadPathReview(t *testing.T, runtime Runtime, path string) *readPathReviewFixture {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	f := &correctionFixture{T: t, Service: s, writer: reviewRuntime(), reviewer: reviewRuntime()}
	backend := &preparingReadPathReviewer{scriptedReviewRuntime: f.reviewer}
	writerRuntime := RuntimeCodex
	if runtime == RuntimeCodex {
		writerRuntime = RuntimeOpenCode
		s.backends.Register(worker.Codex, f.reviewer)
	} else {
		s.backends.Register(worker.Runtime(runtime), backend)
	}
	s.backends.Register(worker.Runtime(writerRuntime), f.writer)

	f.input = StartInput{Repository: initStartupTestRepository(t), Runtime: writerRuntime, Role: writing, Task: "Write an answer",
		Reviewer: ReviewerOptions{Runtime: runtime, VerifyFindings: profilePointer(true)}}
	if path != "" {
		f.input.ReadPaths = []string{path}
	}
	return &readPathReviewFixture{correctionFixture: f, backend: backend}
}

func (f *readPathReviewFixture) start(beforeReview func()) {
	f.Helper()
	receipt, err := f.Start(f.input)
	if err != nil {
		f.Fatal(err)
	}
	f.receipt = receipt
	f.checkout = f.turn(f.writer).Checkout
	f.edit("41")
	if beforeReview != nil {
		beforeReview()
	}
	f.writer.reply <- "Wrote an answer."
	ctx, cancel := context.WithTimeout(f.Context(), 45*time.Second)
	defer cancel()
	f.original, err = f.Wait(ctx, receipt.RequestID)
	if err != nil {
		f.Fatal(err)
	}
	if f.original.Review == nil {
		f.Fatalf("writer did not start a review: %+v", f.original)
	}
}

type preparingReadPathReviewer struct {
	scriptedReviewRuntime
	afterFindings func() error
}

func (*preparingReadPathReviewer) PreparesAtStart() bool { return true }

func (*preparingReadPathReviewer) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, nil
}

func (b *preparingReadPathReviewer) Run(session worker.Session, request worker.Request) (worker.Session, string, error) {
	session, reply, err := b.scriptedReviewRuntime.Run(session, request)
	if reply == actionableVerdict && b.afterFindings != nil {
		session = readPathReviewSession{afterFindings: b.afterFindings}
	}

	return session, reply, err
}

type readPathReviewSession struct {
	shutdownSession
	afterFindings func() error
}

func (s readPathReviewSession) EndWorkerProcesses() error { return s.afterFindings() }
