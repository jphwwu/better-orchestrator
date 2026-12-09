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

			f := startReadPathReview(t, runtime, link, nil)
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
	home := t.TempDir()
	t.Setenv("HOME", home)
	spec := reviewTestReadPath(t, home)
	secretStore := filepath.Join(home, ".ssh")
	if err := os.Mkdir(secretStore, 0700); err != nil {
		t.Fatal(err)
	}

	f := startReadPathReview(t, RuntimeOpenCode, spec, func() {
		if err := os.Remove(spec); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secretStore, spec); err != nil {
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

func startReadPathReview(t *testing.T, runtime Runtime, path string, beforeReview func()) *correctionFixture {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	f := &correctionFixture{T: t, Service: s, writer: reviewRuntime(), reviewer: reviewRuntime()}
	s.backends.Register(worker.Codex, f.writer)
	s.backends.Register(worker.Runtime(runtime), f.reviewer)
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write an answer",
		ReadPaths: []string{path}, Reviewer: ReviewerOptions{Runtime: runtime, VerifyFindings: profilePointer(true)}}
	receipt, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	f.receipt = receipt
	f.checkout = f.turn(f.writer).Checkout
	f.edit("41")
	if beforeReview != nil {
		beforeReview()
	}
	f.writer.reply <- "Wrote an answer."
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f.original, err = s.Wait(ctx, receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if f.original.Review == nil {
		t.Fatalf("writer did not start a review: %+v", f.original)
	}
	return f
}
