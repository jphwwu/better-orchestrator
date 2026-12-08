package integration

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testWorkerIdentity struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	RunLabel string `json:"run_label"`
}

func TestWorkerIdentityAppearsInCLIAndMCPAndTUIAfterRestart(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	start := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Inspect the checkout.",
		"--name", "Repository Scout", "--kind", "researcher", "--run", "Release audit")
	expectModelReply(h, start)
	legacy := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review this repository.")
	expectModelReply(h, legacy)

	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()
	session := connectMCP(h)

	type workerList struct {
		Workers []struct {
			ID string `json:"id"`
			testWorkerIdentity
		}
	}
	want := map[string]testWorkerIdentity{
		start.WorkerID:  {Name: "Repository Scout", Kind: "researcher", RunLabel: "Release audit"},
		legacy.WorkerID: {Name: filepath.Base(h.repo)},
	}
	cliWorkers := cliJSON[workerList](h, "list")
	mcpWorkers := mcpJSON[workerList](h, session, "list_workers", map[string]any{})
	for _, list := range []workerList{cliWorkers, mcpWorkers} {
		if len(list.Workers) != len(want) {
			t.Fatalf("listed workers = %+v", list.Workers)
		}
		for _, worker := range list.Workers {
			if expected, exists := want[worker.ID]; !exists || worker.testWorkerIdentity != expected {
				t.Fatalf("worker %s identity = %+v", worker.ID, worker.testWorkerIdentity)
			}
		}
	}

	cliStatus := cliJSON[testWorkerIdentity](h, "status", start.RequestID)
	mcpStatus := mcpJSON[testWorkerIdentity](h, session, "request_status", map[string]any{"request_id": start.RequestID})
	if cliStatus != want[start.WorkerID] || mcpStatus != want[start.WorkerID] {
		t.Fatalf("worker identity from status: CLI %+v, MCP %+v", cliStatus, mcpStatus)
	}

	terminal := openTerminal(h)
	terminal.expect(h.context, t, "Repository Scout")
	terminal.expect(h.context, t, "researcher")
}

func TestRenameWorkerAcrossCLIAndMCP(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)
	startArgs := map[string]any{
		"repository": h.repo, "task": "Review this repository.", "submission_id": "named-review",
		"name": "Initial reviewer", "kind": "reviewer", "run_label": "Release audit",
	}
	start := mcpJSON[testReceipt](h, session, "start_worker", startArgs)
	expectModelReply(h, start)

	want := testWorkerIdentity{Name: "MCP reviewer", Kind: "reviewer", RunLabel: "Release audit"}
	renamed := mcpJSON[testWorkerIdentity](h, session, "rename_worker", map[string]any{
		"worker_id": start.WorkerID, "name": want.Name,
	})
	if renamed != want || cliJSON[testWorkerIdentity](h, "status", start.RequestID) != want {
		t.Fatalf("MCP rename = %+v, want %+v", renamed, want)
	}

	want.Name = "CLI reviewer " + strings.Repeat("ä", 27)
	unclean := "CLI\x1b[31m\nreviewer\x1b[0m\t" + strings.Repeat("ä", 35)
	renamed = cliJSON[testWorkerIdentity](h, "rename", "--worker", start.WorkerID, "--name", unclean)
	status := mcpJSON[testWorkerIdentity](h, session, "request_status", map[string]any{"request_id": start.RequestID})
	if renamed != want || status != want {
		t.Fatalf("CLI rename = %+v, MCP status = %+v, want %+v", renamed, status, want)
	}

	want.RunLabel = "Release follow-up"
	renamed = mcpJSON[testWorkerIdentity](h, session, "rename_worker", map[string]any{
		"worker_id": start.WorkerID, "run_label": want.RunLabel,
	})
	if renamed != want {
		t.Fatalf("MCP run-only rename = %+v, want %+v", renamed, want)
	}

	want.RunLabel = ""
	renamed = cliJSON[testWorkerIdentity](h, "rename", "--worker", start.WorkerID, "--run", "")
	if renamed != want {
		t.Fatalf("CLI clear run label = %+v, want %+v", renamed, want)
	}

	expectMCPRequestError(h, session, "rename_worker", map[string]any{"worker_id": start.WorkerID}, "name or run label must be provided")
	if replay := mcpJSON[testReceipt](h, session, "start_worker", startArgs); replay != start {
		t.Fatalf("retry after rename returned %+v, want %+v", replay, start)
	}
	for field, value := range map[string]string{"name": "Replacement reviewer", "kind": "implementer", "run_label": "Another run"} {
		previous := startArgs[field]
		startArgs[field] = value
		expectMCPStartError(h, session, startArgs, "submission ID is already associated with a different submission")
		startArgs[field] = previous
	}

	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()
	if status := cliJSON[testWorkerIdentity](h, "status", start.RequestID); status != want {
		t.Fatalf("worker identity after restart = %+v, want %+v", status, want)
	}
}

func TestRenameWorkerFromTheTerminal(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review again.",
		"--name", "Original reviewer", "--kind", "reviewer")
	expectModelReply(h, worker)

	terminal := openTerminal(h)
	terminal.expect(h.context, t, "Original reviewer · read-only")
	ctx, cancel := context.WithTimeout(h.context, 5*time.Second)
	defer cancel()
	terminal.typeKeys(t, "\x1b[18~")
	terminal.expect(ctx, t, "Rename worker")
	terminal.typeKeys(t, "\x15")
	terminal.typeKeys(t, "Terminal reviewer")
	terminal.typeKeys(t, "\t")
	terminal.expect(ctx, t, "› Run label")
	terminal.typeKeys(t, "Release audit")
	terminal.typeKeys(t, "\r")
	terminal.expect(ctx, t, "Terminal reviewer · read-only")

	want := testWorkerIdentity{Name: "Terminal reviewer", Kind: "reviewer", RunLabel: "Release audit"}
	if status := cliJSON[testWorkerIdentity](h, "status", worker.RequestID); status != want {
		t.Fatalf("worker after terminal rename = %+v, want %+v", status, want)
	}
}
