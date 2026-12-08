package integration

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type testRevision struct {
	Head        string `json:"head"`
	Changes     string `json:"changes"`
	Unborn      bool   `json:"unborn"`
	Unavailable bool   `json:"unavailable"`
}

type requestWithRevision struct {
	testRequest
	Revision *testRevision `json:"revision"`
}

func TestCodexRequestsRecordTheRevisionOfEachCheckoutState(t *testing.T) {
	var prompt atomic.Value
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := rawModelUserMessages(r)
		if err != nil || len(messages) == 0 {
			t.Errorf("missing Codex task: %v", err)
			http.Error(w, "missing task", http.StatusBadRequest)
			return
		}

		prompt.Store(messages[len(messages)-1])
		scriptedReply(w, r)
	}))

	head := commitInitialFile(h)
	const firstTask = "Review the initial commit."
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", firstTask)
	if first := waitForRequestRevision(h, worker); first != (testRevision{Head: head}) {
		t.Fatalf("initial revision = %+v, want clean HEAD %s", first, head)
	}
	expectRevisionBeforeTask(t, prompt.Load().(string), "HEAD "+head+" (clean).", firstTask)

	submit := func(task string) (testReceipt, testRevision) {
		t.Helper()
		receipt := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", task)
		return receipt, waitForRequestRevision(h, receipt)
	}
	write := func(name, content string) {
		t.Helper()
		writeClaudeTestFile(t, filepath.Join(h.repo, name), content)
	}

	write(".git/info/exclude", "ignored.txt\n")
	write("shared.txt", "staged\n")
	gitInCheckout(h, h.repo, "add", "shared.txt")
	write("shared.txt", "unstaged\n")
	write("untracked.txt", "untracked\n")

	const dirtyTask = "Review the dirty checkout."
	dirtyRequest, dirty := submit(dirtyTask)
	if dirty.Head != head || len(dirty.Changes) != 64 || dirty.Unavailable {
		t.Fatalf("dirty revision = %+v", dirty)
	}
	expectRevisionBeforeTask(t, prompt.Load().(string), "HEAD "+head+", changes "+dirty.Changes+".", dirtyTask)

	write("ignored.txt", "ignored\n")
	if _, stable := submit("Review again with an ignored file."); stable != dirty {
		t.Fatalf("ignored file changed the revision: %+v -> %+v", dirty, stable)
	}
	write("untracked.txt", "different\n")
	if _, changed := submit("Review the changed untracked file."); changed.Head != head || changed.Changes == dirty.Changes || len(changed.Changes) != 64 {
		t.Fatalf("untracked edit did not change the revision: %+v -> %+v", dirty, changed)
	}

	gitInCheckout(h, h.repo, "add", "shared.txt", "untracked.txt")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Commit changes")
	newHead := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	const followUp = "Review the new commit."
	if _, afterCommit := submit(followUp); afterCommit != (testRevision{Head: newHead}) {
		t.Fatalf("new revision = %+v, want clean HEAD %s", afterCommit, newHead)
	}
	expectRevisionBeforeTask(t, prompt.Load().(string), "HEAD "+newHead+" (clean).", followUp)

	h.crash()
	h.startService()
	if restored := waitForRequestRevision(h, dirtyRequest); restored != dirty {
		t.Fatalf("restored revision = %+v, want %+v", restored, dirty)
	}
}

func TestClaudeCodeProviderReceivesTheRequestRevisionBeforeTheTask(t *testing.T) {
	const task = "Review the unborn repository."
	var prompt atomic.Value
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		for _, message := range request.Messages {
			for _, block := range message.Content {
				if message.Role == "user" && strings.Contains(block.Text, task) {
					prompt.Store(block.Text)
				}
			}
		}
		claudeSSE(w, request.Model, 1, "end_turn", claudePacket{"type": "text", "text": "Reviewed."})
	})

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", task)
	if revision := waitForRequestRevision(h, receipt); revision != (testRevision{Unborn: true}) {
		t.Fatalf("revision = %+v, want an unborn HEAD", revision)
	}
	text, _ := prompt.Load().(string)
	expectRevisionBeforeTask(t, text, "no commits yet (clean).", task)
}

func TestOpenCodeProviderReceivesTheRequestRevisionBeforeTheTask(t *testing.T) {
	const task = "Review this OpenCode checkout."
	var prompt atomic.Value
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		for _, text := range request.userTexts() {
			if strings.Contains(text, task) && !strings.Contains(text, "Reply with only the title") {
				prompt.Store(text)
			}
		}
		return map[string]any{"content": "Reviewed."}
	})
	h := newSessionFixture(t)
	head := commitInitialFile(h)
	writeClaudeTestFile(t, filepath.Join(h.repo, "shared.txt"), "Uncommitted source checkout edit.\n")

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--role", "writing", "--repo", h.repo, "--task", task)
	if revision := waitForRequestRevision(h, receipt); revision != (testRevision{Head: head}) {
		t.Fatalf("revision = %+v, want clean HEAD %s", revision, head)
	}
	text, _ := prompt.Load().(string)
	expectRevisionBeforeTask(t, text, "HEAD "+head+" (clean).", task)
}

func waitForRequestRevision(h *harness, receipt testReceipt) testRevision {
	h.t.Helper()
	result := cliJSON[requestWithRevision](h, "wait", receipt.RequestID)
	status := cliJSON[requestWithRevision](h, "status", receipt.RequestID)
	if result.Status != "completed" || result.Revision == nil || status.Revision == nil || *status.Revision != *result.Revision {
		h.t.Fatalf("request revision differs between wait and status or is missing: wait=%+v status=%+v", result, status)
	}

	return *result.Revision
}

func expectRevisionBeforeTask(t *testing.T, prompt, revision, task string) {
	t.Helper()
	if !strings.Contains(prompt, "Request revision: "+revision+"\n\n"+task) || strings.Count(prompt, "Request revision: ") != 1 {
		t.Errorf("prompt lacks exactly one revision line immediately before %q: %q", task, prompt)
	}
}
