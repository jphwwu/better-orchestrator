package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRunWaitRepeatNamesAckOnStderrAndReportsLiveState(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--run", "night", "--task", independent)
	args := []string{"wait", "--run", "night", "--until-quiescent", "--debounce", "0", "--timeout", "10"}
	stdout, stderr, err := cliOutput(owner, args...)
	if err != nil || stderr != "" {
		t.Fatalf("first wait = %v, stderr %q", err, stderr)
	}
	// The first reader has exited without an ack. Read its output only after
	// a second wait retrieves the bundle.
	followUp := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", thinkingTask)
	waitForRunFollowUp(t, owner, followUp.RequestID)
	repeated, notice, err := cliOutput(owner, args...)
	if err != nil {
		t.Fatalf("repeat wait = %v, stderr %q", err, notice)
	}
	id, sent := runBundle(t, stdout)
	if id == "" || sent.Repeat || !sent.Quiescent || !slices.Equal(entryRequests(sent), []string{first.RequestID}) {
		t.Fatalf("first wait = %+v, want the finished request in a quiescent run", sent)
	}
	_, again := runBundle(t, repeated)
	requireLiveRunRepeat(t, sent, again, followUp)
	requireRunRepeatNotice(t, notice, id)

	brief, notice, err := cliOutput(owner, append(slices.Clone(args), "--brief")...)
	if err != nil {
		t.Fatalf("brief repeat = %v, stderr %q", err, notice)
	}
	requireRunRepeatNotice(t, notice, id)
	lines := strings.Split(strings.TrimSpace(brief), "\n")
	if len(lines) != 3 || lines[0] != "bundle: "+id || !strings.Contains(lines[2], first.RequestID) {
		t.Fatalf("brief stdout = %q, want the bundle line and first reply", brief)
	}
	metadata, busyJSON, _ := strings.Cut(lines[1], " | busy: ")
	var busy []core.RunBusy
	if err := json.Unmarshal([]byte(busyJSON), &busy); err != nil || metadata != "woke_for: repeat | more: false | repeat: true" || !reflect.DeepEqual(busy, again.Busy) {
		t.Fatalf("brief metadata = %q, want the repeated bundle and busy worker from JSON", lines[1])
	}

	stdout, stderr, err = cliOutput(owner, "wait", "--run", "night", "--until-quiescent", "--ack", id, "--timeout", "1")
	if err != nil || stderr != "" {
		t.Fatalf("acknowledging wait = %v, stderr %q", err, stderr)
	}
	if _, timeout := runBundle(t, stdout); timeout.BundleID != "" || timeout.Repeat || timeout.Quiescent || timeout.WokeFor != core.WokeForTimeout || !reflect.DeepEqual(timeout.Busy, again.Busy) {
		t.Fatalf("acknowledging wait = %+v, want a timeout with the follow-up still working and no repeat", timeout)
	}

	releaseThinkingFixture(h, nextThinkingChunk)
	releaseThinkingFixture(h, finishThinkingTurn)
	next, err := waitRun(owner, "night", "--until-quiescent")
	if err != nil {
		t.Fatalf("wait for the follow-up = %v: %s", err, next)
	}
	if nextID, bundle := runBundle(t, next); nextID == "" || nextID == id || bundle.Repeat || !slices.Equal(entryRequests(bundle), []string{followUp.RequestID}) {
		t.Fatalf("wait for the follow-up = %+v, want a new bundle with only the follow-up", bundle)
	}
}

func TestRunWaitRepeatAfterUpgradeCanBeReadByThePreviousCLI(t *testing.T) {
	const previousRunWaitCommit = "e06c333cc5d10b1e9086fcfb48955842ee68c011"
	previousBinary, err := buildDeliveryRevision("before-run-repeat-state", previousRunWaitCommit)
	if err != nil {
		if strings.Contains(err.Error(), "git archive") {
			t.Skipf("the checkout lacks the previous run wait build: %v", err)
		}
		t.Fatal(err)
	}

	h := newSessionFixture(t)
	h.crash()
	previous := withBinary(h, previousBinary)
	previous.startService()
	previousOwner := inClaudeConversation(previous, deliveryOwnerSession)
	first := cliJSON[testReceipt](previousOwner, "start", "--repo", h.repo, "--run", "night", "--task", independent)
	stdout, err := waitRun(previousOwner, "night", "--until-quiescent")
	if err != nil {
		t.Fatalf("previous wait = %v: %s", err, stdout)
	}
	id, sent := runBundle(t, stdout)
	if id == "" || !sent.Quiescent || !slices.Equal(entryRequests(sent), []string{first.RequestID}) {
		t.Fatalf("previous wait = %+v, want a quiescent bundle", sent)
	}

	// The older service does not register its sockets. Only the harness
	// has the evidence needed to clear the exact sockets its fixture opened.
	sockets := map[string]os.FileInfo{}
	for _, name := range []string{"coordinator.sock", "tui.sock"} {
		path := filepath.Join(previous.stateDir, name)
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Type() != os.ModeSocket {
			t.Fatalf("older fixture socket %s: %v, %v", path, info, err)
		}
		sockets[path] = info
	}
	previous.crash()
	for path, info := range sockets {
		if current, err := os.Lstat(path); err != nil || !os.SameFile(info, current) {
			t.Fatalf("older fixture socket changed after the crash: %s (%v)", path, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	h.startService()
	owner := inClaudeConversation(h, deliveryOwnerSession)
	followUp := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", thinkingTask)
	waitForRunFollowUp(t, owner, followUp.RequestID)
	stdout, err = waitRun(previousOwner, "night", "--until-quiescent")
	if err != nil {
		t.Fatalf("previous CLI after the upgrade = %v: %s", err, stdout)
	}
	_, again := runBundle(t, stdout)
	requireLiveRunRepeat(t, withoutPreviousNoReview(sent), again, followUp)

	releaseThinkingFixture(h, nextThinkingChunk)
	releaseThinkingFixture(h, finishThinkingTurn)
	stdout, err = waitRun(previousOwner, "night", "--until-quiescent", "--ack", id)
	if err != nil {
		t.Fatalf("previous CLI confirming the old bundle = %v: %s", err, stdout)
	}
	if nextID, bundle := runBundle(t, stdout); nextID == "" || nextID == id || bundle.Repeat || !slices.Equal(entryRequests(bundle), []string{followUp.RequestID}) {
		t.Fatalf("previous CLI after the ack = %+v, want a new bundle with only the follow-up", bundle)
	}
}

// withoutPreviousNoReview drops the review_outcome "no review" that a build
// before ticket #102 derived for a read-only worker. The outcome is derived
// when a bundle is returned, not stored, so the upgraded service leaves it
// out on the repeat; every other field must stay the same.
func withoutPreviousNoReview(bundle core.RunBundle) core.RunBundle {
	bundle.Entries = slices.Clone(bundle.Entries)
	for i := range bundle.Entries {
		if bundle.Entries[i].ReviewOutcome == "no review" {
			bundle.Entries[i].ReviewOutcome = ""
		}
	}
	return bundle
}

func waitForRunFollowUp(t *testing.T, h *harness, request string) {
	t.Helper()
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", request).Status == "working"
	})
}

func requireLiveRunRepeat(t *testing.T, sent, again core.RunBundle, followUp testReceipt) {
	t.Helper()
	if again.BundleID != sent.BundleID || !again.Repeat || again.WokeFor != core.WokeForRepeat || again.Quiescent ||
		again.More != sent.More || !reflect.DeepEqual(again.Entries, sent.Entries) || len(again.Busy) != 1 ||
		again.Busy[0].WorkerID != followUp.WorkerID || again.Busy[0].RequestID != followUp.RequestID || !slices.Equal(again.Busy[0].Reasons, []string{"working"}) {
		t.Fatalf("repeat wait = %+v, want the entries from %+v and busy follow-up %+v", again, sent, followUp)
	}
}

func requireRunRepeatNotice(t *testing.T, notice, id string) {
	t.Helper()
	if !strings.Contains(notice, "repeat") || !strings.Contains(notice, "--ack "+id) {
		t.Fatalf("repeat stderr = %q, want a repeat notice with --ack %s", notice, id)
	}
}
