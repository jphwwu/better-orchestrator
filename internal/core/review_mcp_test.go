package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A Codex reviewer or verifier inherits the writer's MCP server selection,
// an empty selection included, while a writer without one leaves it to the
// Codex configuration. Reviewers and verifiers of other runtimes get no
// selection and keep their own configuration.

func TestNewReviewWorkerInheritsCodexMCPServerSelection(t *testing.T) {
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	for _, tc := range []struct {
		name     string
		selected []string
	}{
		{"no selection", nil},
		{"empty selection", []string{}},
		{"named servers", []string{"alpha", "beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := Worker{ID: "worker_writer", Runtime: RuntimeCodex, Role: writing}
			writer.StartAccess.MCPServers = tc.selected
			for _, runtime := range []Runtime{RuntimeCodex, RuntimeOpenCode, RuntimeClaudeCode} {
				run := s.newReviewWorker(writer, "request_writer", ReviewerSpec{Runtime: runtime}, "reviewer", "Review of ")
				got := run.worker.MCPServers
				if runtime != RuntimeCodex {
					if got != nil {
						t.Fatalf("%s reviewer got MCP servers %#v, want no selection", runtime, got)
					}
					continue
				}
				if !slices.Equal(got, tc.selected) || (got == nil) != (tc.selected == nil) {
					t.Fatalf("Codex reviewer MCP servers = %#v, want %#v", got, tc.selected)
				}
				if len(got) > 0 && &got[0] == &tc.selected[0] {
					t.Fatal("the Codex reviewer shares the writer's MCP server slice")
				}
			}

			// The verifier of a panel is built the same way.
			verifier := s.newReviewWorker(writer, "request_writer", ReviewerSpec{Runtime: RuntimeCodex}, "verifier", "Verification of ")
			if !slices.Equal(verifier.worker.MCPServers, tc.selected) || (verifier.worker.MCPServers == nil) != (tc.selected == nil) {
				t.Fatalf("Codex verifier MCP servers = %#v, want %#v", verifier.worker.MCPServers, tc.selected)
			}
		})
	}
}

func TestCodexReviewPanelInheritsWriterMCPServers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selected []string
	}{
		{"chosen servers", []string{"alpha"}},
		{"empty selection", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
			writer, other := reviewRuntime(), reviewRuntime()
			s.backends.Register(worker.Codex, writer.withCodexDescription())
			s.backends.Register(worker.OpenCode, other.withOpenCodeModelChecks())
			input := StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Implement the answer",
				MCPServers: tc.selected,
				Reviewer: ReviewerOptions{VerifyFindings: profilePointer(true), CorrectionRounds: 1,
					Reviewers: []ReviewerSpec{{Runtime: RuntimeCodex}, {Runtime: RuntimeOpenCode, Model: "test/reviewer"}}}}
			receipt, err := s.Start(input)
			if err != nil {
				t.Fatal(err)
			}

			write := waitScriptedTurn(t, writer)
			requireMCPSelection(t, write.Descriptor.MCPServers, tc.selected)
			editReviewAnswer(t, write.Checkout, "41")
			writer.reply <- "Initial implementation"
			original := waitReviewRequest(t, s, receipt.RequestID)
			if original.Review == nil || len(original.Review.Reviewers) != 2 {
				t.Fatalf("review panel = %+v", original.Review)
			}

			// The Codex reviewer inherits the selection; the OpenCode one gets none.
			codex := waitScriptedTurn(t, writer)
			if !strings.Contains(codex.Task, "Independently review") {
				t.Fatalf("Codex reviewer task: %s", codex.Task)
			}
			requireMCPSelection(t, codex.Descriptor.MCPServers, tc.selected)
			if openCode := waitScriptedTurn(t, other); openCode.Descriptor.MCPServers != nil {
				t.Fatalf("OpenCode reviewer MCP servers = %#v, want no selection", openCode.Descriptor.MCPServers)
			}

			writer.reply <- actionableVerdict
			other.reply <- `{"verdict":"clean"}`
			waitReviewRequest(t, s, original.Review.Reviewers[0].RequestID)
			panel := waitReviewRequest(t, s, original.Review.Reviewers[1].RequestID)
			// The panel returns to pending while the verifier runs.
			if panel.Review.Verification == nil || len(panel.Review.Findings) != 1 {
				t.Fatalf("panel after both reviewers = %+v", panel.Review)
			}

			// The verifier inherits the selection as well.
			verification := waitScriptedTurn(t, writer)
			if !strings.Contains(verification.Task, "Try to refute each finding") {
				t.Fatalf("verifier task: %s", verification.Task)
			}
			requireMCPSelection(t, verification.Descriptor.MCPServers, tc.selected)
			_, findingIDs, ok := strings.Cut(verification.Task, "\nFindings:\n")
			var findings []struct{ ID string }
			if !ok || json.Unmarshal([]byte(findingIDs), &findings) != nil || len(findings) != 1 {
				t.Fatalf("missing finding IDs in verifier task: %s", verification.Task)
			}
			writer.reply <- singleDecision(findings[0].ID, "confirmed")
			verified := waitReviewRequest(t, s, panel.Review.Verification.RequestID)
			if verified.Correction == nil || verified.Correction.Round != 1 {
				t.Fatalf("correction after verification: %+v", verified.Correction)
			}

			// The fresh reviewers of the correction round inherit it too.
			fix := waitScriptedTurn(t, writer)
			if !strings.Contains(fix.Task, "Correct the following independent review findings") {
				t.Fatalf("correction task: %s", fix.Task)
			}
			editReviewAnswer(t, fix.Checkout, "42")
			writer.reply <- "Corrected the answer."
			round := waitReviewRequest(t, s, verified.Correction.current().WriterRequestID)
			if round.Review == nil || len(round.Review.Reviewers) != 2 {
				t.Fatalf("round review = %+v", round.Review)
			}
			nextCodex := waitScriptedTurn(t, writer)
			if !strings.Contains(nextCodex.Task, "Independently review") {
				t.Fatalf("round reviewer task: %s", nextCodex.Task)
			}
			requireMCPSelection(t, nextCodex.Descriptor.MCPServers, tc.selected)
			waitScriptedTurn(t, other)
			writer.reply <- `{"verdict":"clean"}`
			other.reply <- `{"verdict":"clean"}`
			waitReviewRequest(t, s, round.Review.Reviewers[0].RequestID)
			waitReviewRequest(t, s, round.Review.Reviewers[1].RequestID)
			final := waitReviewRequest(t, s, receipt.RequestID)
			if final.Correction == nil || final.Correction.StopReason != "clean" {
				t.Fatalf("correction outcome: %+v", final.Correction)
			}

			// The selection is stored with the reviewer's worker record and
			// holds after a service restart.
			restored := restartService(t, copyReviewRecords(t, s.stateDir))
			after, err := restored.Status(original.Review.Reviewers[0].RequestID)
			if err != nil {
				t.Fatal(err)
			}
			requireMCPSelection(t, after.MCPServers, tc.selected)
		})
	}
}

func TestIndependentReviewAndFollowUpReviewInheritWriterMCPServers(t *testing.T) {
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer := reviewRuntime()
	s.backends.Register(worker.Codex, writer.withCodexDescription())
	selection := []string{"alpha", "beta"}
	receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Implement the answer", MCPServers: selection})
	if err != nil {
		t.Fatal(err)
	}
	write := waitScriptedTurn(t, writer)
	requireMCPSelection(t, write.Descriptor.MCPServers, selection)
	editReviewAnswer(t, write.Checkout, "41")
	writer.reply <- "Initial implementation"
	if _, err := s.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	// A review of the finished request: the review command and review_request.
	review, err := s.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: receipt.RequestID, Reviewer: ReviewerOptions{Runtime: RuntimeCodex}})
	if err != nil {
		t.Fatal(err)
	}
	first := waitScriptedTurn(t, writer)
	if !strings.Contains(first.Task, "Independently review") {
		t.Fatalf("reviewer task: %s", first.Task)
	}
	requireMCPSelection(t, first.Descriptor.MCPServers, selection)
	writer.reply <- `{"verdict":"clean"}`
	if _, err := s.Wait(t.Context(), review.RequestID); err != nil {
		t.Fatal(err)
	}

	// A follow-up with its own review.
	followUp, err := s.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Extend the answer", Reviewer: ReviewerOptions{Runtime: RuntimeCodex}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	next := waitScriptedTurn(t, writer)
	editReviewAnswer(t, next.Checkout, "42")
	writer.reply <- "Extended the answer"
	extended, err := s.Wait(t.Context(), followUp.RequestID)
	if err != nil || extended.Review == nil {
		t.Fatalf("follow-up review = %+v, %v", extended.Review, err)
	}
	second := waitScriptedTurn(t, writer)
	if !strings.Contains(second.Task, "Independently review") {
		t.Fatalf("follow-up reviewer task: %s", second.Task)
	}
	requireMCPSelection(t, second.Descriptor.MCPServers, selection)
	writer.reply <- `{"verdict":"clean"}`
	if _, err := s.Wait(t.Context(), extended.Review.ReviewerRequestID); err != nil {
		t.Fatal(err)
	}
}

// requireMCPSelection compares two MCP server selections, keeping the
// difference between no selection (nil) and an empty one.
func requireMCPSelection(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) || (got == nil) != (want == nil) {
		t.Fatalf("MCP servers = %#v, want %#v", got, want)
	}
}

func waitScriptedTurn(t *testing.T, backend scriptedReviewRuntime) worker.Request {
	t.Helper()
	select {
	case request := <-backend.started:
		return request
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a scripted turn")
	}
	return worker.Request{}
}

func waitReviewRequest(t *testing.T, s *Service, id string) Request {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request, err := s.Wait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func editReviewAnswer(t *testing.T, checkout, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(checkout, "answer"), []byte(value+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}
