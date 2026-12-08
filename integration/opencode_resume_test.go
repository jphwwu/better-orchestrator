package integration

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// runAcrossARestart starts a read-only OpenCode worker, runs one request
// that carries a marker word, restarts the service and returns the reply to
// a follow-up together with the native session the worker owned before the
// restart. restart repeats the restart with another follow-up.
type resumeRun struct {
	original string
	reply    string
	owned    func() core.Worker
	restart  func(task string) string
}

func runAcrossARestart(t *testing.T, h *harness, name string) resumeRun {
	t.Helper()

	session := connectSession(h, name, "--session", "native-resume")
	first := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Remember the pomegranate.",
	})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": first.RequestID}); result.Status != "completed" {
		t.Fatalf("first request = %+v", result)
	}

	owned := func() core.Worker {
		t.Helper()
		for _, candidate := range mcpJSON[struct {
			Workers []core.Worker `json:"workers"`
		}](h, session, "list_workers", struct{}{}).Workers {
			if candidate.ID == first.WorkerID {
				return candidate
			}
		}
		t.Fatalf("worker %s is not listed", first.WorkerID)
		return core.Worker{}
	}
	original := owned().NativeSessionID
	if original == "" {
		t.Fatal("the worker did not record its native session")
	}

	restart := func(task string) string {
		t.Helper()
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, func() bool {
			return !slices.ContainsFunc(listedSessions(h), func(candidate sessionInfo) bool { return candidate.ID == "native-resume" })
		})
		session = connectSession(h, name, "--session", "native-resume")

		follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": first.WorkerID, "task": task})
		result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID})
		if result.Status != "completed" {
			t.Fatalf("follow-up request = %+v", result)
		}
		return result.Reply
	}

	reply := restart("What did I ask you to remember?")
	return resumeRun{original: original, reply: reply, owned: owned, restart: restart}
}

func TestOpenCodeRecoveryResumesTheOwnedNativeSession(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "known")
	run := runAcrossARestart(t, newOpenCodeFixture(t), "Native resume")

	if !strings.Contains(run.reply, "resumed="+run.original) {
		t.Errorf("the owned session was not resumed: %q", run.reply)
	}
	if strings.Contains(run.reply, "deleted=") {
		t.Errorf("a resumed session must not be deleted: %q", run.reply)
	}
	if strings.Contains(run.reply, "New request:") || strings.Contains(run.reply, "pomegranate") {
		t.Errorf("a resumed session already holds the earlier requests, so no excerpts follow: %q", run.reply)
	}
	if state := run.owned(); state.NativeSessionID != run.original || len(state.AbandonedSessionIDs) != 0 {
		t.Errorf("ownership after the resume = %+v, want only %s", state, run.original)
	}
}

func TestOpenCodeResumedSessionStillReceivesRepositoryInstructions(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "known")
	h := newOpenCodeFixture(t)
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "AGENTS.md"), "Always mention the coconut convention.\n")

	run := runAcrossARestart(t, h, "Native resume instructions")

	if !strings.Contains(run.reply, "resumed="+run.original) {
		t.Fatalf("the owned session was not resumed: %q", run.reply)
	}
	if !strings.Contains(run.reply, "Always mention the coconut convention.") {
		t.Errorf("the first prompt after the resume dropped the repository instructions: %q", run.reply)
	}
	if strings.Contains(run.reply, "Excerpts from this worker's prior conversation") {
		t.Errorf("a resumed session must not repeat excerpts: %q", run.reply)
	}
}

func TestOpenCodeWithoutResumeSupportKeepsTheOwnedSessionForALaterResume(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	run := runAcrossARestart(t, newOpenCodeFixture(t), "Native resume unavailable")

	if !strings.Contains(run.reply, "pomegranate") {
		t.Errorf("without resume the excerpts must continue the worker: %q", run.reply)
	}
	if strings.Contains(run.reply, "deleted="+run.original) {
		t.Errorf("an OpenCode without resume must not delete a session a newer one could still resume: %q", run.reply)
	}
	if state := run.owned(); state.NativeSessionID != run.original || len(state.AbandonedSessionIDs) != 1 {
		t.Errorf("ownership = %+v, want %s kept as the worker's session and the fresh one owned for removal", state, run.original)
	}
}

func TestOpenCodeRecoveryKeepsTheOwnedSessionWhenResumeFailsForAnotherReason(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "busy")
	h := newOpenCodeFixture(t)
	run := runAcrossARestart(t, h, "Native resume busy")

	if !strings.Contains(run.reply, "pomegranate") || !strings.Contains(run.reply, "New request:") {
		t.Errorf("the fresh session must carry excerpts of the earlier requests: %q", run.reply)
	}
	if strings.Contains(run.reply, "deleted="+run.original) {
		t.Errorf("a session that may still exist must not be deleted after a failed resume: %q", run.reply)
	}
	state := run.owned()
	if state.NativeSessionID != run.original || len(state.AbandonedSessionIDs) != 1 {
		t.Fatalf("ownership = %+v, want %s kept as the worker's session and the fresh one owned for removal", state, run.original)
	}
	fallback := state.AbandonedSessionIDs[0]

	// The next restart resumes the kept session, which never saw the
	// requests of the fallback session, so their excerpts still follow.
	h.env = append(h.env, "BO_TEST_OPENCODE_RESUME=known")
	reply := run.restart("And after that?")
	if !strings.Contains(reply, "resumed="+run.original) {
		t.Fatalf("the kept session was not resumed: %q", reply)
	}
	if !strings.Contains(reply, "What did I ask you to remember?") {
		t.Errorf("the resumed session lacks the requests of the fallback session: %q", reply)
	}
	if !strings.Contains(reply, "deleted="+fallback) {
		t.Errorf("the fallback session must be retired once the kept one resumed: %q", reply)
	}
}

func TestOpenCodeRecoveryRetiresASessionOpenCodeNoLongerHas(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "unknown")
	run := runAcrossARestart(t, newOpenCodeFixture(t), "Native resume fails")

	if !strings.Contains(run.reply, "pomegranate") || !strings.Contains(run.reply, "New request:") {
		t.Errorf("the fresh session must carry excerpts of the earlier requests: %q", run.reply)
	}
	if !strings.Contains(run.reply, "deleted="+run.original) {
		t.Errorf("the session that could not be resumed must be retired afterwards: %q", run.reply)
	}
	if state := run.owned(); state.NativeSessionID == run.original || len(state.AbandonedSessionIDs) != 0 {
		t.Errorf("ownership = %+v, want only the fresh session", state)
	}
}

func TestOpenCodeReopenAfterACancelDoesNotResume(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	t.Setenv("BO_TEST_OPENCODE_RESUME", "known")
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Native resume cancel")

	active := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Wait for cancel.",
	})
	pollUntil(t, func() bool {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": active.RequestID}).Reply != ""
	})
	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": active.WorkerID})
	if outcome := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": active.RequestID}); outcome.Status != "canceled" {
		t.Fatalf("canceled request = %+v", outcome)
	}

	follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": active.WorkerID, "task": "Continue."})
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID})
	if result.Status != "completed" {
		t.Fatalf("follow-up = %+v", result)
	}
	if strings.Contains(result.Reply, "resumed=") {
		t.Errorf("only a service restart resumes the stored session: %q", result.Reply)
	}
	if !strings.Contains(result.Reply, "New request:") {
		t.Errorf("the fresh session must carry excerpts as before: %q", result.Reply)
	}
}
