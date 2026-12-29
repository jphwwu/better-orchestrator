package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestHistoricalCheckAcrossConversationF10AndCLI(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_REPO", "")
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())
	h := newSessionFixtureWithHandler(t, nil)
	base := commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	const check = "grep -qx main shared.txt"
	writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing",
		"--check", check, "--task", independent)
	finished := cliJSON[core.Request](owner, "wait", writer.RequestID)
	if finished.Status != "completed" || finished.Check == nil || finished.Check.Status != "passed" ||
		finished.Check.Revision.Head != base || finished.Check.Revision.Tree == "" {
		t.Fatalf("original request: %+v", finished)
	}
	waitForDeliveryWorkerReady(owner, writer.WorkerID)
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
	path := filepath.Join(tree.Path, "shared.txt")
	original := readFile(t, path)
	assertCLI := func(id, match string, ready bool) {
		t.Helper()
		got := cliJSON[core.RequestChanges](owner, "changes", id)
		if got.RequestID != id || got.Check == nil || got.Check.Status != "passed" ||
			got.Acceptance.CheckMatch != match || got.Acceptance.Ready != ready {
			t.Fatalf("changes %s, expected %s and ready=%t: %+v", id, match, ready, got)
		}
		if id == writer.RequestID && got.Check.Revision != finished.Check.Revision {
			t.Fatalf("original check revision changed: %+v", got.Check.Revision)
		}
	}

	const f10 = "\x1b[21~"
	const esc = "\x1b"
	const historical = "Check · passed · historical"
	const unknown = "Current validity unknown"
	const differed = "Revision differed at last F10 inspection"
	small := openTerminalAt(h, 24, 80)
	large := openTerminalAt(h, 30, 105)
	showSmall := func(texts ...string) {
		t.Helper()
		small.expectScreen(t, 24, 80, strings.Join(texts, ", "), screenHas(texts...))
	}
	showLarge := func(texts ...string) {
		t.Helper()
		large.expectScreen(t, 30, 105, strings.Join(texts, ", "), screenHas(texts...))
	}
	showSmall(historical, "Request "+writer.RequestID, "HEAD "+base[:12], unknown, "Latest acceptance · F10 then R")
	showLarge(historical, unknown)

	assertCLI(writer.RequestID, "verified", true)
	small.typeKeys(t, f10)
	showSmall("Acceptance · ready for manual decision", "Check passed (revision verified)")

	writeTestFile(t, path, "changed\n")
	manual := exec.CommandContext(h.context, "grep", "-qx", "main", "shared.txt")
	manual.Dir, manual.Env = tree.Path, h.env
	if err := manual.Run(); err == nil || manual.ProcessState == nil || manual.ProcessState.ExitCode() != 1 {
		t.Fatalf("expected the same check to fail after changing shared.txt: %v", err)
	}
	assertCLI(writer.RequestID, "stale", false)
	small.typeKeys(t, "r")
	showSmall("Acceptance · blocked", "Check passed (revision stale)")
	small.typeKeys(t, esc)
	showSmall(historical, differed)
	showLarge(historical, unknown) // The other reader has not opened F10.

	writeTestFile(t, path, original)
	assertCLI(writer.RequestID, "verified", true)
	small.typeKeys(t, f10)
	showSmall("Acceptance · ready for manual decision")
	small.typeKeys(t, esc)
	showSmall(historical, unknown)
	small.detach(h.context, t)

	moveAcceptanceHead(h, tree.Path)
	assertCLI(writer.RequestID, "stale", false)
	large.typeKeys(t, f10)
	showLarge("Acceptance · blocked", "Check passed (revision stale)")
	large.typeKeys(t, esc)
	showLarge(historical, differed)
	// A replacement service may reuse the same socket and worker IDs.
	// Wait for discovery, then explicitly select the recovered writer.
	reconnect := func(requestID string) {
		t.Helper()
		h.crash()
		h.startService()
		waitForWriterInspection(h, requestID)
		showLarge("Selection cleared", "Press ↓ or click an agent")
		large.typeKeys(t, "\x1b[B")
	}
	reconnect(writer.RequestID)
	showLarge(historical, unknown)
	assertCLI(writer.RequestID, "stale", false)

	next := cliJSON[testReceipt](owner, "submit", "--worker", writer.WorkerID, "--task", independent)
	cliJSON[core.Request](owner, "wait", next.RequestID)
	waitForDeliveryWorkerReady(owner, writer.WorkerID)
	assertCLI(next.RequestID, "verified", true)
	assertCLI(writer.RequestID, "stale", false)
	showLarge(historical, "Request "+next.RequestID, unknown)
	reconnect(next.RequestID)
	showLarge(historical, "Request "+next.RequestID, unknown)
	assertCLI(next.RequestID, "verified", true)
	assertCLI(writer.RequestID, "stale", false)
	cliJSON[core.CloseResult](owner, "close", writer.WorkerID, "--wait")
	showLarge("No live workers in this session", "1 closed worker", "Copy preview")
	large.typeKeys(t, openArchiveKey)
	showLarge("Enter open")
	large.typeKeys(t, "\r")
	showLarge("Archived conversation", historical, "Request "+writer.RequestID, "Archived · current validity unknown")
	large.detach(h.context, t)
}
