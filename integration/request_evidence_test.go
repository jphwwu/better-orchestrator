package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// This build recorded uncommitted=false on a mode change hidden from Git.
// Keep its unconfirmed bundle across the upgrade as well as its request.
func TestWriterEvidenceAcrossUpdatesAndLostInspections(t *testing.T) {
	old, err := buildDeliveryRevision("pre-transfer", "3b79ad935ece4983d6148f32cb3e1cdaee367eba")
	if err != nil {
		if strings.Contains(err.Error(), "git archive") {
			t.Skipf("checkout lacks older build: %v", err)
		}
		t.Fatal(err)
	}
	h := newSessionFixture(t)
	commitInitialFile(h)
	gitInCheckout(h, h.repo, "config", "core.filemode", "false")
	shutDown(h)
	older := inCodexThread(withBinary(h, old), deliveryOwnerSession)
	current := inCodexThread(h, deliveryOwnerSession)
	older.startService()
	writer := cliJSON[testReceipt](older, "start", "--repo", h.repo, "--role", "writing", "--task", independent, "--check", "true", "--commit", "never", "--run", "mode")
	first := cliJSON[core.CoordinatorRequest](older, "wait", writer.RequestID)
	cliJSON[core.DeliveryAck](older, "ack", first.AckID)
	path := findWritingCheckout(t, cliJSON[listedWorktrees](older, "list"), writer.WorkerID).Path
	if err := os.Chmod(filepath.Join(path, "shared.txt"), 0755); err != nil {
		t.Fatal(err)
	}
	next := cliJSON[testReceipt](older, "submit", "--worker", writer.WorkerID, "--task", independent)
	id := next.RequestID
	before := cliJSON[core.CoordinatorRequest](older, "wait", id)
	if before.AckID == "" || before.Uncommitted == nil || *before.Uncommitted || !cliJSON[core.RequestChanges](older, "changes", id).Acceptance.Ready {
		t.Fatal("older build did not reproduce the missing mode")
	}
	// The old service can refresh the writer index while computing a
	// diff. Refuse before requesting any legacy inspection.
	stdout, stderr, err := cliOutput(current, "changes", id, "--patch")
	if err == nil || stdout != "" || !strings.Contains(stderr, "better-orchestrator update") {
		t.Fatalf("new reader reached unsafe inspection: %q, %q, %v", stdout, stderr, err)
	}
	output, err := waitRun(older, "mode", "--until-quiescent")
	if err != nil {
		t.Fatal(err)
	}
	bundleID, bundle := runBundle(t, output)
	if bundleID == "" || len(bundle.Entries) != 1 || bundle.Entries[0].RequestID != id || bundle.Entries[0].Uncommitted == nil || *bundle.Entries[0].Uncommitted {
		t.Fatal("expected an unconfirmed older run with uncommitted=false")
	}
	shutDown(older)
	history := filepath.Join(h.stateDir, id+".json")
	saved := filepath.Join(h.stateDir, "delivery-bundles", bundleID+".json")
	record, issued := readFile(t, history), readFile(t, saved)
	current.startService()
	waitForWriterInspection(current, id)
	loseTargetedDelivery(t, current, "changes", id, "--patch")
	// The first reader exits without reading anything. Two later readers,
	// including the earlier client, must still see the same refusal.
	late := current.command("changes", id, "--patch")
	pipe, err := late.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := late.Start(); err != nil {
		t.Fatal(err)
	}
	var readers sync.WaitGroup
	for _, client := range []*harness{current, older} {
		readers.Go(func() {
			data, err := client.command("changes", id, "--patch").Output()
			var c core.RequestChanges
			if err != nil || json.Unmarshal(data, &c) != nil || c.Acceptance.Ready || c.Acceptance.CheckMatch != "verified" ||
				!strings.Contains(strings.Join(c.Acceptance.Blockers, " "), "checkout differs") || c.Acceptance.NextAction == "" {
				t.Errorf("inspection: %+v %v", c.Acceptance, err)
			}
		})
	}
	readers.Wait()
	var delayed core.RequestChanges
	if err := json.NewDecoder(pipe).Decode(&delayed); err != nil || delayed.Transfer.Match != "mismatch" || delayed.Acceptance.Ready {
		t.Errorf("late inspection: %+v %v", delayed.Acceptance, err)
	}
	if err := late.Wait(); err != nil {
		t.Fatal(err)
	}
	session := connectMCP(current)
	for channel, got := range map[string]core.CoordinatorRequest{
		"status":         cliJSON[core.CoordinatorRequest](current, "status", id),
		"request_status": mcpJSON[core.CoordinatorRequest](current, session, "request_status", map[string]any{"request_id": id}),
		"wait":           cliJSON[core.CoordinatorRequest](current, "wait", id),
	} {
		wantAck := ""
		if channel == "wait" {
			wantAck = before.AckID
		}
		if got.Uncommitted != nil || got.WorktreeOutcome != "unknown" || got.Commits == nil || *got.Commits != 0 || got.AckID != wantAck {
			t.Errorf("%s legacy result: %+v ack=%q", channel, got.RequestWorktreeOutcome, got.AckID)
		}
	}
	output, err = waitRun(current, "mode", "--until-quiescent")
	if err != nil {
		t.Fatal(err)
	}
	_, replay := runBundle(t, output)
	if replay.BundleID != bundleID || !replay.Repeat || len(replay.Entries) != 1 || replay.Entries[0].Uncommitted != nil ||
		replay.Entries[0].WorktreeOutcome != "unknown" || !strings.Contains(replay.BriefLines()[0], "uncommitted: unknown") {
		t.Errorf("replayed run: %s", replay.BriefLines())
	}
	if readFile(t, history) != record || readFile(t, saved) != issued {
		t.Fatal("inspection rewrote earlier evidence")
	}
	cliJSON[core.DeliveryAck](current, "ack", bundleID)
}
