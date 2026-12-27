package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The broker keeps one WIP record per checkout. Recovery evidence shows a
// commit as a request's work only where the request's own record or the
// request ID in the broker's record says so.
func TestRecoveryEvidenceAssignsAWIPCommitOnlyToItsRequest(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	base := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "partial.txt", "keep this")
	_, outcome := cancelWriterAndRelease(t, f, func() {})
	id, commit := f.receipt.RequestID, outcome.Commit
	recordPath := filepath.Join(tree.GitDir, "better-orchestrator-wip-commit")
	journalPath := filepath.Join(tree.GitDir, "better-orchestrator-git", "process.json")

	brokerRecord := func(request, commit string) map[string]any {
		record := map[string]any{"Version": 1, "Operation": "fixture", "Branch": tree.Branch, "Before": base, "Commit": commit}
		if request != "" {
			record["Request"] = request
		}
		return record
	}
	write := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// lose drops what the request saved, as a service that stopped before it
	// saved the request's end.
	lose := func(saved string) {
		f.service.mu.Lock()
		defer f.service.mu.Unlock()
		f.service.requests[id].request.WIPCommit = saved
	}
	setStatus := func(status string) {
		f.service.mu.Lock()
		defer f.service.mu.Unlock()
		f.service.requests[id].request.Status = status
	}
	inspect := func() *WorktreeRecovery {
		t.Helper()
		status, err := f.service.InspectRequestStatus(t.Context(), id)
		if err != nil || status.WorktreeRecovery == nil {
			t.Fatalf("status = %+v, %v", status, err)
		}
		return status.WorktreeRecovery
	}
	reset := "git reset --soft " + commit + "~1"
	recovered := func(request string) map[string]any {
		record := brokerRecord(request, commit)
		record["Recovered"] = true
		return record
	}

	if r := inspect(); r.WIPCommit != commit || r.WIPEvidence != "verified" || strings.Contains(r.NextAction, "git reset") {
		t.Fatalf("a saved commit of an undisturbed step: %+v", r)
	}
	write(recordPath, recovered(id))
	if r := inspect(); r.WIPCommit != commit || !strings.Contains(r.NextAction, reset) {
		t.Fatalf("a saved commit of a recovered step: %+v", r)
	}
	write(recordPath, brokerRecord(id, commit))

	lose("")
	if r := inspect(); r.WIPCommit != commit || r.WIPState != "at_head" || r.WIPEvidence != "verified" ||
		r.WIPMessage != recoveredWIPMessage || !strings.Contains(r.NextAction, reset) {
		t.Fatalf("the broker's record names this request: %+v", r)
	}

	// Work committed on top keeps the assignment and withdraws the reset.
	gitFixture(t, tree.Path, "commit", "--allow-empty", "-m", "Later work")
	if r := inspect(); r.WIPCommit != commit || r.WIPState != "not_at_head" || strings.Contains(r.NextAction, "git reset") {
		t.Fatalf("a commit on top of the saved one: %+v", r)
	}
	gitFixture(t, tree.Path, "reset", "--soft", commit)

	write(recordPath, brokerRecord("request_other", commit))
	if r := inspect(); r.WIPCommit != "" || r.WIPState != "" || r.WIPEvidence != "" || strings.Contains(r.NextAction, "git reset") {
		t.Fatalf("the broker's record names another request: %+v", r)
	}

	write(recordPath, brokerRecord("", commit))
	if r := inspect(); r.WIPCommit != commit || r.WIPEvidence != "unproven" || strings.Contains(r.NextAction, "git reset") {
		t.Fatalf("the broker's record of an older build names no request: %+v", r)
	}

	// A request that did not stop claims such a commit no more than a stopped
	// one does, also after the broker recovered it.
	for _, status := range []string{completed, working} {
		setStatus(status)
		write(recordPath, recovered("request_other"))
		if r := inspect(); r.WIPCommit != "" || r.WIPState != "" || r.WIPEvidence != "" || strings.Contains(r.NextAction, "git reset") {
			t.Fatalf("%s request beside another request's commit: %+v", status, r)
		}
		write(recordPath, recovered(""))
		if r := inspect(); r.WIPCommit != commit || r.WIPEvidence != "unproven" || strings.Contains(r.NextAction, "git reset") {
			t.Fatalf("%s request beside a commit of an older build: %+v", status, r)
		}
	}
	setStatus(canceled)

	// A save of this request that stopped before and after the branch update.
	intended := gitFixture(t, tree.Path, "commit-tree", "-p", base, "-m", "Not published", "HEAD^{tree}")
	for _, step := range []struct {
		commit, claimed string
	}{{intended, ""}, {commit, commit}} {
		write(journalPath, map[string]any{"Group": 2, "Started": 1, "Kind": 8, "Before": base, "WIP": brokerRecord(id, step.commit)})
		if r := inspect(); r.WIPCommit != step.claimed || r.WIPEvidence != "pending" || r.NextAction != inspectHeldWorktree {
			t.Fatalf("pending save of %s: %+v", step.commit, r)
		}
	}
	if err := os.Remove(journalPath); err != nil {
		t.Fatal(err)
	}

	// The broker could not record this request's commit, so an earlier record
	// stays and proves nothing about it.
	write(recordPath, brokerRecord("request_other", intended))
	lose(commit)
	if r := inspect(); r.WIPCommit != commit || r.WIPEvidence != "unproven" || strings.Contains(r.NextAction, "git reset") {
		t.Fatalf("saved commit beside another record: %+v", r)
	}
}
