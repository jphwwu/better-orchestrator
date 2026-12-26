package integration

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

// Break the output pipe before start returns, then crash with a durable
// revision while the App Server still withholds thread/start.
func TestWriterCrashAfterLostReceiptBeforePrompt(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_TEST_WITHHOLD_THREAD_START", "1")
	h := newSessionFixture(t)
	base := commitInitialFile(h)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	args := []string{"start", "--repo", h.repo, "--role", "writing", "--submission-id", "lost", "--task", copilottest.DispatchTask}
	loseTargetedDelivery(t, owner, args...)
	workers := cliJSON[core.WorkerList](owner, "list").Workers
	if len(workers) != 1 {
		t.Fatalf("expected one recorded start, got %d", len(workers))
	}
	w := workers[0]
	pollUntil(t, func() bool {
		return cliJSON[core.CoordinatorRequest](owner, "status", w.LatestRequestID).Revision.Head == base
	})
	tree := waitForWritingCheckout(owner, w.ID)
	h.crash()
	h.startService()
	receipt := cliJSON[testReceipt](owner, args...)
	if receipt.WorkerID != w.ID || receipt.RequestID != w.LatestRequestID {
		t.Fatalf("start repeated after lost receipt: %+v", receipt)
	}
	got := cliJSON[core.CoordinatorRequest](owner, "wait", receipt.RequestID)
	if got.Status != "interrupted" || got.Revision.Head != base || got.WorktreeOutcome != "unknown" || got.AckID == "" {
		t.Fatalf("recovered start: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(tree.Path, ".dispatch-prompts")); !os.IsNotExist(err) {
		t.Fatalf("unexpected prompt log before dispatch: %v", err)
	}
}

// Both fakes reach the gate after decoding the prompt, before turn/started,
// the turn/start response, user.message or a session/prompt response.
func TestWriterUnconfirmedDispatch(t *testing.T) {
	for _, runtime := range []string{"codex", "copilot"} {
		effects := []string{"before-write", "after-write"}
		if runtime == "copilot" {
			effects = append(effects, "after-commit")
		}
		for _, effect := range effects {
			for _, victim := range []string{"service", "runtime"} {
				t.Run(runtime+"/"+effect+"/"+victim, func(t *testing.T) {
					testUnconfirmedDispatch(t, runtime, effect, victim)
				})
			}
		}
	}
}

func testUnconfirmedDispatch(t *testing.T, runtime, effect, victim string) {
	var h *harness
	var options []string
	if runtime == "copilot" {
		f := openCopilotWriter(t)
		h, options = f.h, f.startArgs
	} else {
		h = newSessionFixture(t)
	}
	owner := inClaudeConversation(h, deliveryOwnerSession)
	// Only the tracked file counts as a change. The gate and log never
	// enter the index or the request's dirty state.
	if err := os.WriteFile(filepath.Join(h.repo, ".gitignore"), []byte(".dispatch-*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", ".gitignore")
	base := commitInitialFile(h)
	task := copilottest.DispatchTask
	if effect == "after-commit" {
		task += " Commit the change."
		gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
		gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
	} else {
		options = append(options, "--commit", "never")
	}
	args := []string{"start", "--repo", h.repo, "--role", "writing", "--submission-id", "dispatch", "--task", task}
	args = append(args, options...)
	first := cliJSON[testReceipt](owner, args...)
	tree := waitForWritingCheckout(h, first.WorkerID)
	log := filepath.Join(tree.Path, ".dispatch-prompts")
	var pid int
	pollUntil(t, func() bool {
		data, _ := os.ReadFile(log)
		var err error
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 1
	})
	exit := filepath.Join(tree.Path, ".dispatch-exit-"+strconv.Itoa(pid))
	t.Cleanup(func() { _ = os.WriteFile(exit, nil, 0600) })
	start, err := processgroup.LeaderStart(pid)
	if err != nil || start == 0 {
		t.Fatalf("fixture was not alive at gate: %d, %v", start, err)
	}
	before := cliJSON[core.CoordinatorRequest](owner, "status", first.RequestID)
	if before.Status != "working" || before.Revision.Head != base || before.Revision.Changes != "" || before.Reply != "" {
		t.Fatalf("before exit: %+v", before)
	}
	want := "main"
	if effect != "before-write" {
		if err := os.WriteFile(filepath.Join(tree.Path, ".dispatch-write"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, func() bool {
			_, err := os.Stat(filepath.Join(tree.Path, ".dispatch-written"))
			return err == nil
		})
		want += "+write"
	}
	head := gitInCheckout(h, tree.Path, "rev-parse", "HEAD")
	if effect == "after-commit" {
		if gitInCheckout(h, tree.Path, "rev-parse", "HEAD^") != base || gitInCheckout(h, tree.Path, "show", "HEAD:shared.txt") != want {
			t.Fatal("the runtime did not commit its effect exactly once")
		}
	} else if head != base {
		t.Fatal("unexpected commit before exit")
	}
	checkEffect := func() {
		t.Helper()
		if readFile(t, log) != strconv.Itoa(pid)+"\n" || readFile(t, filepath.Join(tree.Path, "shared.txt")) != want ||
			gitInCheckout(h, tree.Path, "rev-parse", "HEAD") != head {
			t.Fatal("unexpected prompt count, file contents or commit")
		}
	}
	checkEffect()
	wantStatus := "interrupted"
	if victim == "service" {
		h.crash()
		h.startService()
	} else {
		wantStatus = "failed"
		if err := os.WriteFile(exit, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	pollUntil(t, func() bool {
		current, err := processgroup.LeaderStart(pid)
		return err == nil && current != start
	})
	if effect == "before-write" {
		// A surviving or replayed prompt would now perform the append.
		if err := os.WriteFile(filepath.Join(tree.Path, ".dispatch-write"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	result := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if result.Status != wantStatus || result.AckID == "" || result.Revision != before.Revision ||
		!strings.Contains(result.Error, "may have") || !strings.Contains(result.Error, "changes") {
		t.Fatalf("recovery: %+v", result)
	}
	dirty := effect == "after-write"
	if victim == "service" {
		if result.CanRetry || result.RetryNote != "" {
			t.Fatalf("interrupted request offered a retry: %+v", result)
		}
		if result.WorktreeOutcome != "unknown" || result.Commits != nil || result.Uncommitted != nil || result.FinishedRevision != (core.RequestRevision{}) {
			t.Fatalf("invented finish evidence: %+v", result)
		}
	} else {
		if !result.CanRetry || !strings.Contains(result.RetryNote, "entire task") ||
			!strings.Contains(result.RetryNote, "request_changes") || !strings.Contains(result.RetryNote, "only the remaining work") {
			t.Fatalf("missing warning about retrying the full task: %+v", result)
		}
		commits := 0
		if effect == "after-commit" {
			commits = 1
		}
		if result.FinishedRevision.Head != head || result.Uncommitted == nil || *result.Uncommitted != dirty || result.Commits == nil || *result.Commits != commits {
			t.Fatalf("wrong saved outcome: %+v", result)
		}
	}
	// Leave the wait unconfirmed, then lose the ack response. Neither a
	// status read nor an identical submission confirms delivery or starts work.
	h.crash()
	h.startService()
	if replay := cliJSON[testReceipt](owner, args...); replay != first {
		t.Fatalf("replayed receipt %+v, want %+v", replay, first)
	}
	status := cliJSON[core.CoordinatorRequest](owner, "status", first.RequestID)
	if status.Status != wantStatus || status.Revision != before.Revision || status.Error != result.Error || status.AckID != "" ||
		status.CanRetry != result.CanRetry || status.RetryNote != result.RetryNote ||
		status.FinishedRevision != result.FinishedRevision || !reflect.DeepEqual(status.RequestWorktreeOutcome, result.RequestWorktreeOutcome) {
		t.Fatalf("status after restart: %+v", status)
	}
	again := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if again.AckID != result.AckID || again.RequestID != first.RequestID || again.WorkerID != first.WorkerID {
		t.Fatalf("lost targeted result: %+v", again)
	}
	changes := cliJSON[core.RequestChanges](owner, "changes", first.RequestID)
	current := changes.Worktree.Revision
	if current.Head != head || current.Unavailable || (current.Changes != "") != dirty {
		t.Fatalf("inspection: %+v", changes)
	}
	checkEffect()
	loseTargetedDelivery(t, owner, "ack", result.AckID)
	h.crash()
	h.startService()
	// Check before retry so the retry cannot hide a lost confirmation.
	if read := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID); read.AckID != "" {
		t.Fatal("restart lost a confirmation after the CLI output pipe broke")
	}
	if ack := cliJSON[core.DeliveryAck](owner, "ack", result.AckID); ack.AckID != result.AckID {
		t.Fatalf("repeated ack: %+v", ack)
	}
	if read := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID); read.AckID != "" {
		t.Fatal("already delivered request got a new ack")
	}
	f := writerFixture{h: h, t: t}
	if !slices.Equal(f.workerRequests(first.WorkerID), []string{first.RequestID}) || !sameCheckout(f.tree(first.WorkerID), tree) {
		t.Fatal("recovery changed the worker's requests or checkout")
	}
	checkEffect()
}

// Leave the first CLI's output unread until another receiver has the
// persisted bundle. Neither a successful send nor a slow reader is an ack.
func TestLateBundleReaderAcrossServiceCrash(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	cmd := owner.command(waitAnyArgs(owner)...)
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		writer.Close()
		t.Fatal(err)
	}
	writer.Close()
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	pollUntil(t, func() bool {
		records, _ := filepath.Glob(filepath.Join(h.stateDir, "delivery-bundles", "bundle_*.json"))
		return len(records) == 1
	})
	other := waitAny(owner)
	requireReceipts(t, other.requests(t), first)
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	late := deliveryOutput{output: output, err: cmd.Wait()}
	requireReceipts(t, late.requests(t), first)
	if late.repeat() || !other.repeat() || late.bundle(t) != other.bundle(t) || late.content() != other.content() {
		t.Fatal("the late receiver and the second receiver got different deliveries")
	}
	h.crash()
	h.startService()
	again := waitAny(owner)
	if !again.repeat() || again.bundle(t) != late.bundle(t) || again.content() != late.content() {
		t.Fatal("lost the bundle without a receiver's ack")
	}
	cliJSON[core.DeliveryAck](owner, "ack", again.bundle(t))
}
