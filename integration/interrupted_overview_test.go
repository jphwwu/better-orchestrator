package integration

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestInterruptedWriterOverview(t *testing.T) {
	for _, name := range []string{"single", "queued"} {
		t.Run(name, func(t *testing.T) {
			h := newSessionFixture(t)
			commitInitialFile(h)
			owner := inClaudeConversation(h, deliveryOwnerSession)
			first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing",
				"--run", "night", "--name", "writer", "--commit", "never", "--task", copilottest.DispatchTask)
			tree := waitForWritingCheckout(h, first.WorkerID)
			writeTestFile(t, filepath.Join(tree.Path, ".dispatch-write"), "")
			pollUntil(t, func() bool {
				_, err := os.Stat(filepath.Join(tree.Path, ".dispatch-written"))
				return err == nil
			})
			requests := []string{first.RequestID}
			if name == "queued" {
				next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
				requests = append(requests, next.RequestID)
			}
			h.crash()
			h.startService()

			for _, request := range requests {
				status := cliJSON[core.CoordinatorRequest](owner, "status", request)
				if status.Status != "interrupted" || status.Reply != "" || status.AckID != "" || status.ResultRead {
					t.Fatalf("recovered request = %+v", status)
				}
			}
			checkOverview := func(state, note string) {
				t.Helper()
				table, stderr, err := cliOutput(owner, "ps", "--run", "night")
				if err != nil || !strings.Contains(table, state+" · "+note) {
					t.Errorf("ps: %v %s\n%s", err, stderr, table)
				}
				terminal := openTerminalAt(h, 30, 120)
				// The row shows the request outcome. The chat shows whether
				// the worker itself is ready to receive another request.
				outcome := note
				if note == "prior interruption" {
					outcome = "completed · " + note
				}
				terminal.expect(h.context, t, "▌ ○ writer "+outcome)
				// With both interrupted requests, the chat opens at the
				// latest reply and the worker status is above the viewport.
				terminal.typeKeys(t, "\x1b[5~")
				terminal.expect(h.context, t, "○ "+state+" · ")
				terminal.detach(h.context, t)
			}
			checkOverview("ready", "interrupted")
			out, err := waitRun(owner, "night", "--timeout", "5")
			if err != nil {
				t.Fatalf("wait --run: %v %s", err, out)
			}
			id, bundle := runBundle(t, out)
			slices.Sort(requests)
			if id == "" || !slices.Equal(entryRequests(bundle), requests) {
				t.Fatalf("run bundle = %+v", bundle)
			}
			for _, entry := range bundle.Entries {
				if entry.Status != "interrupted" || entry.Reply != "" {
					t.Errorf("interrupted entry = %+v", entry)
				}
			}
			// A second receiver can read the same bundle after the first
			// receiver disappears without acknowledging it.
			again, err := waitRun(owner, "night", "--timeout", "5")
			if err != nil {
				t.Fatal(err)
			}
			_, repeat := runBundle(t, again)
			if !repeat.Repeat || repeat.BundleID != id || !slices.Equal(entryRequests(repeat), requests) {
				t.Fatalf("replayed bundle = %+v", repeat)
			}
			cliJSON[core.DeliveryAck](owner, "ack", id)
			checkOverview("ready", "interrupted")

			next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
			result := cliJSON[core.CoordinatorRequest](owner, "wait", next.RequestID)
			if result.Status != "completed" || result.AckID == "" || result.Reply == "" {
				t.Fatalf("follow-up = %+v", result)
			}
			t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
			client, err := local.UserClient()
			if err != nil {
				t.Fatal(err)
			}
			if err := client.MarkResultRead(h.context, next.RequestID); err != nil {
				t.Fatal(err)
			}
			checkOverview("ready, read", "prior interruption")
			for _, request := range requests {
				if got := cliJSON[core.CoordinatorRequest](owner, "wait", request); got.AckID != "" || got.Status != "interrupted" || got.ResultRead {
					t.Fatalf("interrupted request after ack and follow-up = %+v", got)
				}
			}
			if got := cliJSON[core.CoordinatorRequest](owner, "wait", next.RequestID); got.AckID != result.AckID || !got.ResultRead {
				t.Fatalf("read marker affected delivery: %+v", got)
			}
			if got := readFile(t, filepath.Join(tree.Path, "shared.txt")); got != "main+write" {
				t.Fatalf("unexpected writes: %q", got)
			}
		})
	}
}
