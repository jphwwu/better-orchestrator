package integration

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A Codex worker's private TMPDIR and Go build cache are writable inside its
// sandbox. A command the user allows to run outside the sandbox must not
// see anything the worker planted there: Go trusts its build cache.
func TestCodexEscalatedCommandDoesNotSeeTheWorkersCaches(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "go test ./..."},
		{command: `touch "$GOCACHE/planted" "$TMPDIR/planted"`},
		{command: `ls -a "$TMPDIR" "$GOCACHE"; true`, escalated: true},
		{command: `touch "$GOCACHE/after"`},
	}}
	h := newHarness(t, model)
	commitGoModule(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Plant and escalate.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow: HTTP %d", code)
	}
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" {
		t.Fatalf("request = %s (%s)", status.Status, status.Error)
	}

	for step, want := range map[int]string{0: "exited with code 0", 1: "exited with code 0", 3: "exited with code 0"} {
		if out := model.output(step); !strings.Contains(out, want) {
			t.Errorf("step %d did not run in the sandbox: %s", step, out)
		}
	}
	if out := model.output(2); strings.Contains(out, "planted") || !strings.Contains(out, "exited with code 0") {
		t.Errorf("the escalated command saw the worker's files: %s", out)
	}
}
