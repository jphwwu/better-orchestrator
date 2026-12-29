package integration

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	psRetryTask = "Write proof of each overview attempt."
	psRetryFile = "retry-proof.txt"
)

func finishPSRetryFixture[Packet ~map[string]any](turnID string, emit func(string, Packet) error) error {
	before, err := os.ReadFile(psRetryFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := appendFixtureLine(psRetryFile, "attempt"); err != nil {
		return err
	}
	turn := Packet{"id": turnID, "status": "completed"}
	if strings.Count(string(before), "attempt\n") < 2 {
		turn["status"] = "failed"
		turn["error"] = Packet{"message": "Intentional overview fixture failure."}
	} else if err := emit("item/completed", Packet{"item": Packet{"type": "agentMessage", "text": "The retry succeeded."}}); err != nil {
		return err
	}
	return emit("turn/completed", Packet{"turn": turn})
}

func TestPSRetryHistoryStaysSeparateFromDeliveryAndF3(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	const run = "retry audit"
	const check = "test -s " + psRetryFile
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--name", "retry-writer", "--run", run,
		"--role", "writing", "--commit", "never", "--check", check, "--task", psRetryTask)
	tree := waitForWritingCheckout(h, first.WorkerID)
	latest := func() string {
		t.Helper()
		workers := listedWorkers(owner)
		if len(workers) != 1 || workers[0].ID != first.WorkerID {
			t.Fatalf("worker list changed: %+v", workers)
		}
		return workers[0].LatestRequestID
	}
	waitForStatus := func(id, status string) {
		t.Helper()
		pollUntil(t, func() bool {
			r := cliJSON[core.CoordinatorRequest](owner, "status", id)
			return r.Status == status && !r.ResultRead
		})
		waitForDeliveryWorkerReady(owner, first.WorkerID)
	}
	inspectPS := func(state, old string) {
		t.Helper()
		out, stderr, err := cliOutput(owner, "ps", "--mine", "--run", run)
		if err != nil || stderr != "" || !strings.Contains(out, state) ||
			(old != "" && !strings.Contains(out, old)) || (old == "" && strings.Contains(out, "OLD")) ||
			strings.Contains(out, check) || strings.Contains(out, "Intentional overview fixture failure.") {
			t.Fatalf("ps: %v, %q\n%s", err, stderr, out)
		}
	}
	waitForStatus(first.RequestID, "failed")
	inspectPS("✕ failed", "")
	terminal := openTerminalAt(h, 35, 150)
	terminal.expect(h.context, t, ctrlLabel("R")+" retry")
	retry := func(previous, status string) string {
		t.Helper()
		terminal.typeKeys(t, "\x12")
		var next string
		pollUntil(t, func() bool {
			next = latest()
			return next != previous
		})
		waitForStatus(next, status)
		return next
	}
	second := retry(first.RequestID, "failed")
	inspectPS("✕ failed", "✕1")
	terminal.expectScreen(t, 35, 150, "the second failed attempt and the preceding failure", screenHas("1 older failure", ctrlLabel("R")+" retry"))
	finished := retry(second, "completed")
	inspectPS("◐ completed", "✕2")
	terminal.expectScreen(t, 35, 150, "the completed unread worker card, two older failures and the historical check", func(screen string) bool {
		var completed, olderFailures, historicalCheck bool
		for row := range strings.SplitSeq(screen, "\n") {
			card, history, ok := strings.Cut(row, "││")
			if !ok {
				continue
			}
			fields := strings.Fields(strings.TrimPrefix(card, "│"))
			completed = completed || (slices.Contains(fields, "◐") && slices.Contains(fields, "retry-writer") &&
				slices.Contains(fields, "completed"))
			olderFailures = olderFailures || strings.Contains(card, "2 older failures")
			historicalCheck = historicalCheck || strings.Contains(history, "Check · passed · historical")
		}
		return completed && olderFailures && historicalCheck
	})
	terminal.typeKeys(t, "\x0c") // Ctrl+L opens Inbox.
	terminal.expectScreen(t, 35, 150, "the successful Inbox row", screenHas("UNREAD", "completed", "2 older failures"))
	terminal.detach(h.context, t)

	// An abandoned response and another reader leave the same ID pending.
	loseTargetedDelivery(t, owner, "wait", first.RequestID)
	wait := func(id string) core.CoordinatorRequest {
		return cliJSON[core.CoordinatorRequest](owner, "wait", id)
	}
	old := wait(first.RequestID)
	if old.AckID == "" || old.ResultRead || old.Status != "failed" || wait(first.RequestID).AckID != old.AckID {
		t.Fatalf("old failure delivery: %+v", old)
	}
	cliJSON[core.DeliveryAck](owner, "ack", old.AckID)
	inspectPS("◐ completed", "✕2")
	h.crash()
	h.startService()

	inspectPS("◐ completed", "✕2")
	if old = wait(first.RequestID); old.AckID != "" || old.ResultRead {
		t.Fatalf("after restart, the old failure must be delivered and unread: %+v", old)
	}
	secondAck := wait(second).AckID
	before := wait(finished)
	if secondAck == "" || before.AckID == "" || before.Check == nil || before.Check.Status != "passed" || before.ResultRead {
		t.Fatalf("pending deliveries after restart: second ack %q, latest %+v", secondAck, before)
	}
	files := cliJSON[core.RequestChanges](owner, "changes", finished).Worktree
	files.Recovery = nil
	terminal = openTerminalAt(h, 35, 150)
	terminal.expect(h.context, t, "2 older failures")
	terminal.typeKeys(t, "\x1bOR") // F3 reads the oldest unread failure.
	waitForRead := func() bool {
		return cliJSON[core.CoordinatorRequest](owner, "status", first.RequestID).ResultRead
	}
	pollUntil(t, waitForRead)
	inspectPS("◐ completed", "✕1")
	if old = wait(first.RequestID); old.AckID != "" || !old.ResultRead {
		t.Fatalf("after F3, the old failure must be delivered and read: %+v", old)
	}
	if got := wait(second); got.AckID != secondAck || got.ResultRead {
		t.Fatalf("F3 changed the second failure: %+v", got)
	}
	if after := wait(finished); !reflect.DeepEqual(after, before) || latest() != finished {
		t.Fatalf("F3 changed the latest request or its delivery: before %+v, after %+v", before, after)
	}
	after := cliJSON[core.RequestChanges](owner, "changes", finished).Worktree
	after.Recovery = nil
	if !reflect.DeepEqual(after, files) {
		t.Fatalf("F3 changed the worktree: before %+v, after %+v", files, after)
	}
	if contents := readFile(t, filepath.Join(tree.Path, psRetryFile)); contents != strings.Repeat("attempt\n", 3) {
		t.Fatalf("the adapter ran an unexpected number of times: %q", contents)
	}
}
