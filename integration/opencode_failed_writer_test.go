package integration

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A writer that fails after it built most of its work says why and keeps the
// work as a WIP commit on its branch, whatever failed it.
func TestFailedOpenCodeWriterNamesTheDeniedOperationAndKeepsItsWork(t *testing.T) {
	for _, test := range []struct {
		name, task string
		wantError  []string
	}{
		{"denied write outside the worktree", deniedWriteTask, []string{"denied operation", "/etc/outside.txt", "no approval"}},
		{"provider error", providerFailureAfterWorkTask, []string{"Insufficient balance"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newOpenCodeFixture(t)
			base := commitInitialFile(h)
			gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
			gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
			session := connectSession(h, "OpenCode failed writer")

			failed := startOpenCodeRole(h, session, "writing", test.task, map[string]any{"ask_approvals": true})
			result := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", map[string]any{"request_id": failed.RequestID})

			if result.Status != "failed" {
				t.Fatalf("request = %q (%s), want it failed", result.Status, result.Error)
			}
			for _, want := range test.wantError {
				if !strings.Contains(result.Error, want) {
					t.Errorf("error = %q, want it to contain %q", result.Error, want)
				}
			}
			status := mcpJSON[core.CoordinatorRequest](h, session, "request_status", map[string]any{"request_id": failed.RequestID})
			if status.Worktree == nil {
				t.Fatalf("status = %+v, want the writer's worktree", status)
			}
			tree := status.Worktree
			head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
			if head == base || result.WIPCommit != head || status.WIPCommit != head {
				t.Fatalf("wip_commit = %q, status wip_commit = %q, HEAD = %s (base %s)", result.WIPCommit, status.WIPCommit, head, base)
			}
			if subject := gitInCheckout(h, tree.Path, "log", "-1", "--format=%s"); !strings.HasSuffix(subject, " (failed)") {
				t.Errorf("WIP commit message = %q", subject)
			}
			if files := gitInCheckout(h, tree.Path, "show", "--name-only", "--format=", "HEAD"); !strings.Contains(files, "app.txt") {
				t.Errorf("WIP commit holds %q, want app.txt", files)
			}
		})
	}
}
