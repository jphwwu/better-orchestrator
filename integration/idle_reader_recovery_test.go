package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The fake remembers whether the same App Server process handled the
// previous turn. The worker survives recovery with a new native thread.
func TestIdleCodexReaderStartsANewThreadAfterServiceRecovery(t *testing.T) {
	h := newSessionFixture(t)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "codex", "--task", independent)
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" || result.Reply != "Independent session ready." {
		t.Fatalf("initial Codex response = %+v", result)
	}
	followUp := func() testRequest {
		next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", independent)
		return cliJSON[testRequest](h, "wait", next.RequestID)
	}
	if result := followUp(); result.Status != "completed" || result.Reply != "Independent session still available." {
		t.Fatalf("resident Codex response = %+v", result)
	}
	h.crash()
	h.startService()
	if result := followUp(); result.Status != "completed" || result.WorkerID != first.WorkerID || result.Reply != "Independent session ready." {
		t.Fatalf("recovered Codex response = %+v", result)
	}
}

// Exercise the existing service recovery path with a ready reader. A fake
// checkpoint proves wire behavior only. Real Copilot durability and an
// intentional idle shutdown require separate evidence.
func TestIdleCopilotReaderRecoveryPreservesSessionAndDelivery(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "copilot.log")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.LogVariable, logPath)
	copilottest.Set(t, copilottest.ScenarioVariable, copilottest.CreditsReplayOnLoad)
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	unidentified := inClaudeConversation(h, "")
	repository := charterRepository(t, h.repo)
	file := filepath.Join(h.repo, "local-note")
	writeTestFile(t, file, "Uncommitted reader input.\n")
	checkoutStatus := gitInCheckout(h, h.repo, "status", "--porcelain=v1", "--untracked-files=all")
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	tui, err := local.UserClient()
	if err != nil {
		t.Fatal(err)
	}

	const fact = "the migration marker is alder-37"
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--runtime", "copilot", "--model", "gpt-6.2-sol",
		"--task", copilottest.RememberSessionFactTask+fact)
	initial := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if initial.Status != "completed" || initial.AckID == "" || initial.Reply != "Saved the fixture detail." {
		t.Fatalf("first unacknowledged result = %+v", initial)
	}
	before := idleReaderSnapshot(t, h, tui, first.WorkerID)
	if before.OwnerID == "" || before.Worktree != nil || before.Repository != repository || before.NativeSessionID == "" {
		t.Fatalf("reader metadata = %+v", before)
	}
	starts := fakeStarts(t, logPath, first.WorkerID)
	if len(starts) != 1 {
		t.Fatalf("initial runtime processes = %v", starts)
	}
	// Lose a second receiver's output for this same result, leaving the
	// first receiver's acknowledgment outstanding across the crash.
	loseTargetedDelivery(t, owner, "wait", first.RequestID)
	h.crash()
	pollUntil(t, func() bool { return syscall.Kill(starts[0], 0) != nil })
	h.startService()

	if observed := cliJSON[core.CoordinatorRequest](owner, "status", first.RequestID); observed.AckID != "" ||
		observed.Status != initial.Status || !reflect.DeepEqual(observed.Cost, initial.Cost) {
		t.Fatalf("status after restart = %+v, initial result = %+v", observed, initial)
	}
	if out, err := owner.command("reply", first.RequestID).Output(); err != nil || strings.TrimSpace(string(out)) != initial.Reply {
		t.Fatalf("text inspection after restart = %q, %v", out, err)
	}
	after := idleReaderSnapshot(t, h, tui, first.WorkerID)
	if after.OwnerID != before.OwnerID || after.Repository != repository || after.Worktree != nil || after.NativeSessionID != before.NativeSessionID {
		t.Fatalf("reader metadata changed after recovery: %+v", after)
	}
	again := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if again.AckID != initial.AckID || again.Reply != initial.Reply {
		t.Fatalf("wait replay = %+v, want the original result and ack %s", again, initial.AckID)
	}
	if got := fakeStarts(t, logPath, first.WorkerID); len(got) != 1 {
		t.Fatalf("inspection or wait replay started Copilot: %v", got)
	}
	loseTargetedDelivery(t, owner, "ack", initial.AckID)
	if ack := cliJSON[core.DeliveryAck](owner, "ack", initial.AckID); ack.AckID != initial.AckID {
		t.Fatalf("replayed acknowledgement = %+v, want %s", ack, initial.AckID)
	}
	if delivered := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID); delivered.AckID != "" || delivered.Reply != initial.Reply {
		t.Fatalf("after acknowledgement = %+v", delivered)
	}

	submit := []string{"submit", "--worker", first.WorkerID, "--submission-id", "reader-follow-up", "--task", copilottest.RecallSessionFactTask}
	loseTargetedDelivery(t, unidentified, submit...)
	next := cliJSON[testReceipt](unidentified, submit...)
	result := cliJSON[core.CoordinatorRequest](owner, "wait", next.RequestID)
	if next.WorkerID != first.WorkerID || next.RequestID == first.RequestID || result.Status != "completed" ||
		result.Reply != fact || result.AckID == "" || result.Sequence != initial.Sequence+1 {
		t.Fatalf("follow-up after lost submit receipt = %+v", result)
	}
	if result.Cost == nil || result.Cost.Credits == nil || result.Cost.Credits.State != worker.CreditsExact ||
		!result.Cost.Credits.Measured || result.Cost.Credits.NanoAIU == nil || *result.Cost.Credits.NanoAIU != 430_000_000 {
		t.Fatalf("follow-up cost = %+v, want 0.43 credits for this prompt alone", result.Cost)
	}

	if latest := idleReaderSnapshot(t, h, tui, first.WorkerID); latest.OwnerID != before.OwnerID || latest.Worktree != nil ||
		latest.Repository != repository || latest.NativeSessionID != before.NativeSessionID {
		t.Fatalf("reader metadata changed after follow-up: %+v", latest)
	}
	if got := readFile(t, file); got != "Uncommitted reader input.\n" {
		t.Fatalf("reader checkout changed: %q", got)
	}
	if got := gitInCheckout(h, h.repo, "status", "--porcelain=v1", "--untracked-files=all"); got != checkoutStatus {
		t.Fatalf("reader checkout status = %q, want %q", got, checkoutStatus)
	}
	assertIdleReaderCalls(t, logPath, first.WorkerID, before.NativeSessionID, fact)
}

func idleReaderSnapshot(t *testing.T, h *harness, tui *local.Client, workerID string) core.Worker {
	t.Helper()
	snapshot, err := tui.Snapshot(h.context)
	if err != nil || len(snapshot.Workers) != 1 || snapshot.Workers[0].ID != workerID {
		t.Fatalf("reader snapshot = %+v, %v", snapshot, err)
	}
	return snapshot.Workers[0]
}

func assertIdleReaderCalls(t *testing.T, logPath, workerID, sessionID, fact string) {
	t.Helper()
	starts := fakeStarts(t, logPath, workerID)
	if len(starts) != 2 {
		t.Fatalf("Copilot processes = %v, want the initial process and one replacement", starts)
	}
	var loads, prompts []string
	for _, line := range fakeLog(t, logPath) {
		var entry struct {
			Load    string `json:"load"`
			Method  string `json:"method"`
			Running []int  `json:"running"`
			Params  struct {
				Prompt []struct{ Text string } `json:"prompt"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode fake Copilot log: %v", err)
		}
		if entry.Load != "" {
			if len(entry.Running) != 0 {
				t.Fatalf("earlier processes still running during session/load: %v", entry.Running)
			}
			loads = append(loads, entry.Load)
		}
		if entry.Method == "session/prompt" && len(entry.Params.Prompt) == 1 && entry.Params.Prompt[0].Text != copilottest.PolicyCommand {
			prompts = append(prompts, entry.Params.Prompt[0].Text)
		}
	}
	if len(loads) != 1 || loads[0] != sessionID || len(prompts) != 2 ||
		!strings.HasSuffix(prompts[0], fact) || !strings.HasSuffix(prompts[1], "\n\n"+copilottest.RecallSessionFactTask) || strings.Contains(prompts[1], fact) {
		t.Fatalf("loads = %v, model prompts = %q", loads, prompts)
	}
}

// A synthetic fact lives only in the fake App Server. Replaying a task
// excerpt after a crash must not pass the resident-reader context check.
func TestResidentCodexReaderRecallsFactOnlyInOriginalProcess(t *testing.T) {
	h := newSessionFixture(t)
	const fact = "the migration marker is alder-37"
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "codex",
		"--task", copilottest.RememberSessionFactTask+fact)
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "completed" || result.Reply != "Saved the fixture detail." {
		t.Fatalf("initial Codex response = %+v", result)
	}
	recall := func(want string) {
		t.Helper()
		next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", copilottest.RecallSessionFactTask)
		if got := cliJSON[testRequest](h, "wait", next.RequestID); got.Status != "completed" || got.WorkerID != first.WorkerID || got.Reply != want {
			t.Fatalf("Codex recall = %+v, want %q", got, want)
		}
	}
	recall(fact)
	h.crash()
	h.startService()
	recall("No fixture detail.")
}
