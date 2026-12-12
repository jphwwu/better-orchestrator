package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCLISubmitRunQueuesForBusyWorkersAndKeepsConversationsSeparate(t *testing.T) {
	h := newSessionFixture(t)
	mine := inClaudeConversation(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	const label = "Release audit"

	busy := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--run", label, "--task", canceledUsageTask)
	workers := map[string]bool{busy.WorkerID: true}
	for range 8 {
		started := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--run", label, "--task", independent)
		cliJSON[testRequest](mine, "wait", started.RequestID)
		workers[started.WorkerID] = true
	}
	foreign := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--run", label, "--task", independent)
	cliJSON[testRequest](other, "wait", foreign.RequestID)

	result := cliJSON[core.RunSubmitResult](mine, "submit", "--run", label, "--task", independent)
	if len(result.Entries) != 9 || result.Error != "" || result.ClosedWorkers != 0 {
		t.Fatalf("run submit = %+v, want nine receipts", result)
	}
	for _, entry := range result.Entries {
		if !workers[entry.WorkerID] || entry.Receipt == nil || entry.Receipt.WorkerID != entry.WorkerID {
			t.Fatalf("unexpected run entry: %+v", entry)
		}
		delete(workers, entry.WorkerID)
		if entry.WorkerID == busy.WorkerID {
			if status := cliJSON[testRequest](mine, "status", entry.Receipt.RequestID); status.Status != "queued" {
				t.Fatalf("busy worker follow-up = %+v, want queued", status)
			}
			continue
		}
		if status := cliJSON[testRequest](mine, "wait", entry.Receipt.RequestID); status.Status != "completed" {
			t.Fatalf("run follow-up = %+v, want completed", status)
		}
	}
	list := cliJSON[core.WorkerList](other, "list")
	if len(list.Workers) != 1 || list.Workers[0].LatestRequestID != foreign.RequestID {
		t.Fatalf("another conversation received the follow-up: %+v", list)
	}
	cliJSON[core.CancelResult](mine, "cancel", busy.WorkerID)
}

func TestCLISubmitRunCountsClosedWorkersAndSucceedsForAMixedRun(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	const label = "Release audit"
	closed := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", independent)
	cliJSON[testRequest](h, "wait", closed.RequestID)
	cliJSON[core.CloseResult](h, "close", closed.WorkerID)
	open := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", independent)
	cliJSON[testRequest](h, "wait", open.RequestID)

	result := cliJSON[core.RunSubmitResult](h, "submit", "--run", label, "--task", independent)
	if len(result.Entries) != 1 || result.ClosedWorkers != 1 || result.Error != "" ||
		result.Entries[0].WorkerID != open.WorkerID || result.Entries[0].Receipt == nil || result.Entries[0].Error != "" {
		t.Fatalf("mixed run = %+v, want one receipt and one closed worker counted", result)
	}
	cliJSON[testRequest](h, "wait", result.Entries[0].Receipt.RequestID)
	cliJSON[core.CloseResult](h, "close", open.WorkerID)
	result, diagnostic := refusedCLIRunSubmit(h, label)
	if len(result.Entries) != 0 || result.ClosedWorkers != 2 || !strings.Contains(result.Error, "2 closed") ||
		!strings.Contains(diagnostic, "2 closed") {
		t.Fatalf("closed run = %+v, stderr = %q", result, diagnostic)
	}
}

func TestCLISubmitAndWaitNormalizeRunLabels(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	const label = "Release audit"
	const variant = " \x1b[31mRelease\x1b[0m\taudit\n"
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", independent)
	args := []string{"submit", "--task", independent, "--submission-id", "normalize", "--run"}
	submitted := cliJSON[core.RunSubmitResult](h, append(args, variant)...)
	if submitted.RunLabel != label || len(submitted.Entries) != 1 || submitted.Entries[0].Receipt == nil {
		t.Fatalf("submit with an unnormalized label = %+v, want a receipt for %s", submitted, first.WorkerID)
	}
	if repeat := cliJSON[core.RunSubmitResult](h, append(args, label)...); !reflect.DeepEqual(repeat, submitted) {
		t.Fatalf("submit with the normalized label = %+v, want the earlier receipt %+v", repeat, submitted)
	}

	out, err := waitRun(h, variant, "--until-quiescent")
	if err != nil {
		t.Fatalf("wait with an unnormalized label: %v: %s", err, out)
	}
	_, bundle := runBundle(t, out)
	if bundle.RunLabel != label || len(bundle.Entries) != 2 || bundle.BundleID == "" {
		t.Fatalf("wait with an unnormalized label = %+v, want two entries for %q", bundle, label)
	}
}

func TestCLIAndMCPSubmitRunReplayAReceiptAfterTheWorkerCloses(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	const label = "Release audit"
	const submissionID = "retry-after-close"
	started := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", independent)
	cliJSON[testRequest](h, "wait", started.RequestID)

	args := []string{"submit", "--run", label, "--task", independent, "--submission-id", submissionID}
	first := cliJSON[core.RunSubmitResult](h, args...)
	if len(first.Entries) != 1 || first.Entries[0].Receipt == nil || first.Entries[0].WorkerID != started.WorkerID {
		t.Fatalf("first run submit = %+v, want one receipt", first)
	}
	cliJSON[testRequest](h, "wait", first.Entries[0].Receipt.RequestID)
	cliJSON[core.CloseResult](h, "close", started.WorkerID)

	retry := cliJSON[core.RunSubmitResult](h, args...)
	session := connectSession(h, "Shared caller", "--shared")
	replay := mcpJSON[core.RunSubmitResult](h, session, "submit_request", map[string]any{
		"run_label": label, "task": independent, "submission_id": submissionID,
	})
	if retry.ClosedWorkers != 1 || retry.Error != "" || !reflect.DeepEqual(retry.Entries, first.Entries) ||
		!reflect.DeepEqual(retry, replay) {
		t.Fatalf("CLI retry = %+v, MCP retry = %+v, want the earlier receipt %+v", retry, replay, first)
	}
}

func refusedCLIRunSubmit(h *harness, label string) (core.RunSubmitResult, string) {
	h.t.Helper()
	cmd := h.command("submit", "--run", label, "--task", independent)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		h.t.Fatalf("run submit exit = %v, stdout = %s, stderr = %s", err, out, stderr.String())
	}
	var result core.RunSubmitResult
	if err := json.Unmarshal(out, &result); err != nil {
		h.t.Fatalf("decode refused run: %v, stdout = %s, stderr = %s", err, out, stderr.String())
	}
	return result, stderr.String()
}

func TestCLIAndMCPSubmitRunRecoverReceiptsAfterDisconnect(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	const label = "Release audit"
	const submissionID = "retry-run"
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", independent)
	second := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", independent)
	args := map[string]any{"run_label": label, "task": independent, "submission_id": submissionID}
	disconnect := sendUnobservedMCPCall(h, "submit_request", args)
	accepted := waitForLatestReceipt(h, first)
	disconnect()

	retry := cliJSON[core.RunSubmitResult](h, "submit", "--run", label, "--task", independent, "--submission-id", submissionID)
	session := connectSession(h, "Shared caller", "--shared")
	replay := mcpJSON[core.RunSubmitResult](h, session, "submit_request", args)
	if len(retry.Entries) != 2 || !reflect.DeepEqual(retry, replay) {
		t.Fatalf("CLI retry = %+v, MCP replay = %+v", retry, replay)
	}
	for _, entry := range retry.Entries {
		if entry.Receipt == nil || (entry.WorkerID == first.WorkerID && entry.Receipt.RequestID != accepted.RequestID) {
			t.Fatalf("first accepted request was %s, retry entry = %+v", accepted.RequestID, entry)
		}
		cliJSON[testRequest](h, "wait", entry.Receipt.RequestID)
	}
	if list := cliJSON[core.WorkerList](h, "list"); len(list.Workers) != 2 {
		t.Fatalf("retry changed workers: %+v", list)
	} else {
		for _, worker := range list.Workers {
			if (worker.ID != first.WorkerID && worker.ID != second.WorkerID) || len(worker.RequestIDs) != 2 {
				t.Fatalf("worker %s has requests %v, want one start and one follow-up", worker.ID, worker.RequestIDs)
			}
		}
	}
}

func TestCLIStartAndSubmitPassMultilineTaskFilesAndStdinUnchanged(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	const task = "  First line with `quotes` and $variables\r\n\nLast line.\n\n"
	path := filepath.Join(h.repo, "task with spaces.md")
	if err := os.WriteFile(path, []byte(task), 0600); err != nil {
		t.Fatal(err)
	}
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task-file", path)
	cmd := h.command("submit", "--worker", first.WorkerID, "--task-file", "-")
	cmd.Stdin = strings.NewReader(task)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("submit from stdin: %v\n%s", err, out)
	}
	var second testReceipt
	if err := json.Unmarshal(out, &second); err != nil {
		t.Fatalf("decode receipt: %v\n%s", err, out)
	}
	for _, id := range []string{first.RequestID, second.RequestID} {
		if status := cliJSON[core.CoordinatorRequest](h, "status", id, "--full"); status.Task != task {
			t.Fatalf("request %s task = %q, want %q", id, status.Task, task)
		}
	}
	empty := filepath.Join(h.repo, "empty.md")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{empty, filepath.Join(h.repo, "missing.md")} {
		for _, args := range [][]string{{"start", "--repo", h.repo}, {"submit", "--worker", first.WorkerID}} {
			if out, err := h.command(append(args, "--task-file", source)...).CombinedOutput(); err == nil {
				t.Fatalf("accepted invalid task file %q: %s", source, out)
			}
		}
	}
	if list := cliJSON[core.WorkerList](h, "list"); len(list.Workers) != 1 || len(list.Workers[0].RequestIDs) != 2 {
		t.Fatalf("invalid task files changed the number of workers or requests: %+v", list)
	}
}
