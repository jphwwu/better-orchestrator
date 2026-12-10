package integration

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	installedCancelTask = "Work until you are stopped."
	installedRecallTask = "What did I ask you first?"
)

// cancelProvider is the scripted model of the installed cancel tests. It
// records the follow-up's request, which shows whether the follow-up ran
// in the session of the canceled request.
type cancelProvider struct {
	mu       sync.Mutex
	started  bool
	followUp *openCodeModelRequest
}

func (p *cancelProvider) recordFollowUp(request openCodeModelRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.followUp = &request
}

func (p *cancelProvider) start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started = true
}

func (p *cancelProvider) hasStarted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started
}

// requireSameSession fails unless the follow-up reached the model with the
// canceled request in its history and without excerpts.
func (p *cancelProvider) requireSameSession(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.followUp == nil || !p.followUp.hasUserText(installedCancelTask) {
		t.Fatalf("the follow-up did not see the canceled request: %+v", p.followUp)
	}
	if p.followUp.hasUserText("Excerpts from this worker's prior conversation") {
		t.Fatal("the follow-up got excerpts instead of its session")
	}
}

func cancelAndRecall(t *testing.T, h *harness, receipt testReceipt) {
	t.Helper()
	cliJSON[core.CancelResult](h, "cancel", receipt.WorkerID, "--no-wip")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "canceled" {
		t.Fatalf("canceled request = %+v", result)
	}
	follow := cliJSON[testReceipt](h, "submit", "--worker", receipt.WorkerID, "--task", installedRecallTask)
	if result := cliJSON[core.Request](h, "wait", follow.RequestID); result.Status != "completed" {
		t.Fatalf("follow-up = %+v", result)
	}
}

// A real OpenCode keeps its session when a read-only worker's turn is
// canceled while the model works: the follow-up runs in it.
func TestInstalledOpenCodeReadOnlyCancelKeepsTheSession(t *testing.T) {
	provider := &cancelProvider{}
	release := make(chan struct{})
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		switch {
		case !request.hasTool("read"):
			return map[string]any{"content": "Title"}
		case request.hasUserText(installedRecallTask):
			provider.recordFollowUp(request)
			return map[string]any{"content": "You asked me to work."}
		}
		// The model works until the test released it after the cancel.
		provider.start()
		<-release
		return map[string]any{"content": "Too late."}
	})
	h := newSessionFixture(t)
	t.Cleanup(func() { close(release) })

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", installedCancelTask)
	pollUntil(t, provider.hasStarted)

	cancelAndRecall(t, h, receipt)
	provider.requireSameSession(t)
}

// A real OpenCode writer canceled while Better Orchestrator runs its command
// in the host sandbox: the command stops, and the follow-up runs in the same
// session.
func TestInstalledOpenCodeWriterCancelDuringAHostCommandKeepsTheSession(t *testing.T) {
	provider := &cancelProvider{}
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		switch {
		case !request.hasTool(shellToolName):
			return map[string]any{"content": "Title"}
		case request.hasUserText(installedRecallTask):
			provider.recordFollowUp(request)
			return map[string]any{"content": "You asked me to work."}
		case !request.hasResult("long"):
			return shellToolCall("long", "touch started.txt; sleep 4; touch finished.txt")
		}
		return map[string]any{"content": "Finished."}
	})
	setWorkerIdentity(t)
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--role", "writing", "--task", installedCancelTask)
	checkout := waitForWritingCheckout(h, receipt.WorkerID).Path
	pollUntil(t, func() bool {
		_, err := os.Stat(filepath.Join(checkout, "started.txt"))
		return err == nil
	})
	started := time.Now()

	cancelAndRecall(t, h, receipt)
	provider.requireSameSession(t)
	time.Sleep(time.Until(started.Add(5 * time.Second)))
	if _, err := os.Stat(filepath.Join(checkout, "finished.txt")); !os.IsNotExist(err) {
		t.Fatalf("the host sandbox command went on after the cancel: %v", err)
	}
	if strings.TrimSpace(readFile(t, filepath.Join(checkout, "shared.txt"))) != "main" {
		t.Fatal("the worktree changed")
	}
}
