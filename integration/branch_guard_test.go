package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// A Codex writing worker is told its branch through developer instructions,
// even when the repository's AGENTS.md asks for another one. If it still runs
// `git switch -c`, the command is denied without asking the user, the denial
// is recorded with its reason, and the worker stays on its branch.
func TestCodexWriterStaysOnItsAssignedBranch(t *testing.T) {
	const command = "git switch -c codex/03-feature"
	var mu sync.Mutex
	var requests []string
	var denial string

	model := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Input []struct {
				CallID string `json:"call_id"`
				Type   string
				Output string
			}
		}
		_ = json.Unmarshal(body, &payload)

		mu.Lock()
		requests = append(requests, string(body))
		mu.Unlock()

		for _, item := range payload.Input {
			if item.Type == "function_call_output" && item.CallID == "switch-1" {
				mu.Lock()
				denial = item.Output
				mu.Unlock()
				scriptedReply(w, r)
				return
			}
		}

		args, _ := json.Marshal(map[string]any{"cmd": command, "justification": "Create the branch AGENTS.md asks for", "sandbox_permissions": "require_escalated", "login": false})
		writeResponse(w, "switch-1", map[string]any{"type": "function_call", "id": "switch-1", "call_id": "switch-1", "name": "exec_command", "arguments": string(args)})
	}

	h := newHarness(t, http.HandlerFunc(model))
	if err := os.WriteFile(filepath.Join(h.repo, "AGENTS.md"), []byte("Work on a branch named codex/<n>-<slug>.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "AGENTS.md")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add AGENTS.md")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Implement ticket 03 on codex/03-feature.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)

	status := cliJSON[struct {
		Status    string
		Error     string
		Approvals []struct {
			State   string
			Command string
			Reason  string
			Result  string
		}
	}](h, "wait", receipt.RequestID)
	if status.Status != "completed" {
		t.Fatalf("request did not complete without a user decision: %+v", status)
	}

	if len(status.Approvals) != 1 {
		t.Fatalf("want one recorded approval, got %+v", status.Approvals)
	}
	recorded := status.Approvals[0]
	if recorded.State != "denied" || !strings.Contains(recorded.Command, command) ||
		!strings.Contains(recorded.Reason, tree.Branch) || recorded.Result != "declined" {
		t.Fatalf("the denial was not recorded with its reason: %+v", recorded)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) == 0 || !strings.Contains(requests[0], tree.Branch) || !strings.Contains(requests[0], "Never create, rename or switch to another branch") {
		t.Errorf("first model request lacks the charter naming %s:\n%s", tree.Branch, firstOf(requests))
	}
	if lower := strings.ToLower(denial); !strings.Contains(lower, "reject") && !strings.Contains(lower, "deni") && !strings.Contains(lower, "declin") {
		t.Errorf("the worker did not receive the denial: %q", denial)
	}
	if !strings.Contains(requests[len(requests)-1], "Commit there; the coordinating agent handles branches") {
		t.Errorf("the worker did not receive the reason:\n%s", requests[len(requests)-1])
	}

	if branch := gitInCheckout(h, tree.Path, "branch", "--show-current"); branch != tree.Branch {
		t.Errorf("worker moved to %q, want %q", branch, tree.Branch)
	}
	if created := gitInCheckout(h, h.repo, "branch", "--list", "codex/*"); created != "" {
		t.Errorf("a codex branch exists: %q", created)
	}
}

func firstOf(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
