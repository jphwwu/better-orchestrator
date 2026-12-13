package integration

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A Codex reviewer inherits the writer's MCP server selection, an empty one
// included, and opens its thread in the review snapshot with exactly those
// servers. The selection is stored with the reviewer's worker record.
func TestCodexReviewerInheritsTheWriterMCPServerSelection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		selected    []string
		thread      map[string]bool
		independent bool
	}{
		{"chosen servers with the start review", []string{"alpha"}, map[string]bool{"alpha": true, "beta": false}, false},
		{"empty selection by review request", []string{}, map[string]bool{"alpha": false, "beta": false}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
			service, reopen, repo, _ := openMCPServerService(t, dir)
			input := core.StartInput{Repository: repo, Role: "writing", Task: pendingQuestionTask, MCPServers: tc.selected}
			if !tc.independent {
				input.Reviewer = core.ReviewerOptions{Runtime: core.RuntimeCodex}
			}
			receipt := startMCPServerWorker(t, service, input)

			// The writer's own thread opens with the selected servers.
			waitMCPServerThread(t, dir)
			assertMCPThreadOpen(t, dir, tc.thread)

			// Change the worktree while the writer waits for its answer.
			var writer core.RequestStatus
			pollUntil(t, func() bool {
				writer, _ = service.Status(receipt.RequestID)
				return writer.Worktree != nil && len(writer.Questions) > 0
			})
			if err := os.WriteFile(filepath.Join(writer.Worktree.Path, "answer"), []byte("41\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := service.AnswerQuestion(writer.Questions[0].ID, worker.QuestionAnswers{"format": {"plain"}}); err != nil {
				t.Fatal(err)
			}
			finished := waitForMCPServerRequest(t, service, receipt.RequestID)
			if finished.Status != "completed" {
				t.Fatalf("writer = %+v", finished)
			}

			var reviewerID string
			if tc.independent {
				// A review of the finished request: review_request.
				review, err := service.StartIndependentReview(t.Context(), core.ReviewRequestInput{
					RequestID: receipt.RequestID, Reviewer: core.ReviewerOptions{Runtime: core.RuntimeCodex}})
				if err != nil {
					t.Fatal(err)
				}
				reviewerID = review.RequestID
			} else {
				if finished.Review == nil {
					t.Fatalf("writer finished without a review: %+v", finished)
				}
				reviewerID = finished.Review.ReviewerRequestID
			}
			reviewed := waitForMCPServerRequest(t, service, reviewerID)
			if reviewed.Status != "completed" {
				t.Fatalf("reviewer = %+v", reviewed)
			}

			// The reviewer opened its thread in the snapshot with the same
			// selection, never with more servers than the writer.
			assertMCPThreadOpen(t, dir, tc.thread)
			requireMCPServerSelection(t, reviewed.MCPServers, tc.selected)

			// The selection is stored with the reviewer's worker record and
			// holds after a service restart.
			service = reopen()
			after, err := service.Status(reviewerID)
			if err != nil {
				t.Fatal(err)
			}
			requireMCPServerSelection(t, after.MCPServers, tc.selected)
		})
	}
}

// A reviewer runs in a snapshot directory outside the writer's repository, so
// an inherited name that only the repository's project configuration defines
// is unknown there. The review fails as incomplete instead of silently
// starting with every configured server.
func TestCodexReviewerWithInheritedUnknownMCPServerFailsIncomplete(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, _, repo, state := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Role: "writing", Task: pendingQuestionTask,
		MCPServers: []string{"alpha"}, Reviewer: core.ReviewerOptions{Runtime: core.RuntimeCodex}})

	// The writer's own thread opens in the repository, where alpha is known.
	waitMCPServerThread(t, dir)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": true, "beta": false})

	// The reviewer's snapshot directory knows only the global configuration.
	writeMCPServerFixture(t, dir, "thread-config", `{"result":{"config":{"mcp_servers":{"beta":{}}}}}`)

	var writer core.RequestStatus
	pollUntil(t, func() bool {
		writer, _ = service.Status(receipt.RequestID)
		return writer.Worktree != nil && len(writer.Questions) > 0
	})
	if err := os.WriteFile(filepath.Join(writer.Worktree.Path, "answer"), []byte("41\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.AnswerQuestion(writer.Questions[0].ID, worker.QuestionAnswers{"format": {"plain"}}); err != nil {
		t.Fatal(err)
	}
	finished := waitForMCPServerRequest(t, service, receipt.RequestID)
	if finished.Status != "completed" || finished.Review == nil {
		t.Fatalf("writer = %+v", finished)
	}

	// The refused name fails the review; no thread opens beyond the selection.
	reviewed := waitForMCPServerRequest(t, service, finished.Review.ReviewerRequestID)
	if reviewed.Status != "failed" || !strings.Contains(reviewed.Error, `unknown Codex MCP server "alpha"; available names: ["beta"]`) ||
		strings.Contains(reviewed.Error+reviewed.Reply, "fixture-private-") {
		t.Fatalf("reviewer = status %s, error %q", reviewed.Status, reviewed.Error)
	}
	if strings.Contains(readFile(t, filepath.Join(state, finished.Review.ReviewerRequestID+".json")), "fixture-private-") {
		t.Fatal("the reviewer record contains MCP configuration values")
	}
	assertMCPThreadOpen(t, dir, nil)
	parent, err := service.Status(receipt.RequestID)
	if err != nil || parent.Review == nil || parent.Review.Status != "incomplete" ||
		!strings.Contains(parent.Review.Reason, `unknown Codex MCP server "alpha"`) {
		t.Fatalf("writer review = %+v, %v", parent.Review, err)
	}
}

func waitMCPServerThread(t *testing.T, dir string) {
	t.Helper()
	pollUntil(t, func() bool {
		paths, err := filepath.Glob(filepath.Join(dir, "thread.*"))
		return err == nil && len(paths) == 1
	})
}

// requireMCPServerSelection compares two MCP server selections, keeping the
// difference between no selection (nil) and an empty one.
func requireMCPServerSelection(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) || (got == nil) != (want == nil) {
		t.Fatalf("MCP servers = %#v, want %#v", got, want)
	}
}
