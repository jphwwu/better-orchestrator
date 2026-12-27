package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type checkedRequest struct {
	Reply         string               `json:"reply"`
	Status        string               `json:"status"`
	ReviewOutcome string               `json:"review_outcome"`
	Check         *core.CheckRun       `json:"check"`
	Review        *core.Review         `json:"review"`
	Correction    *core.CorrectionLoop `json:"correction"`
}

type checkStep struct{ expect, command, reply string }

// A scripted provider that answers each request with the next step.
func checkProvider(t *testing.T, steps []checkStep, calls *atomic.Int32, reviewCheck ...string) http.Handler {
	var snapshot atomic.Value
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		i := int(calls.Add(1)) - 1
		body, err := io.ReadAll(r.Body)
		if err != nil || i >= len(steps) || !strings.Contains(string(body), steps[i].expect) {
			t.Errorf("unexpected scripted provider request at step %d", i+1)
			http.Error(w, "unexpected scripted turn", http.StatusBadRequest)
			return
		}
		if match := coverageID.FindSubmatch(body); match != nil {
			snapshot.Store(string(match[1]))
		}
		step := steps[i]
		id := fmt.Sprintf("step-%d", i+1)
		if step.command == "" {
			if len(reviewCheck) > 0 && strings.HasPrefix(step.reply, `{"verdict":`) {
				id, _ := snapshot.Load().(string)
				if id == "" {
					t.Error("reviewer never received a snapshot")
				}
				step.reply = answerCoverage(id, step.reply, reviewCheck[0], step.expect == "Independently review")
			}
			conversationReply(w, id, step.reply)
			return
		}
		args, err := json.Marshal(map[string]any{"cmd": step.command, "login": false})
		if err != nil {
			t.Error(err)
			http.Error(w, "command", http.StatusInternalServerError)
			return
		}
		writeResponse(w, "response-"+id, map[string]any{"id": "function-" + id, "type": "function_call", "name": "exec_command", "call_id": id, "arguments": string(args)})
	})
}

// The service runs the check after the writer, a failed check goes back to
// the writer as a correction, and the review starts only after a passing one.
func TestCLIFailedCheckGoesBackToTheWriterBeforeTheReview(t *testing.T) {
	var calls atomic.Int32
	steps := []checkStep{
		{"Implement the answer", "printf '41\\n' > shared.txt", ""},
		{"step-1", "", "Implemented."},
		{"The check failed: grep -qx 42 shared.txt, exit 1", "printf '42\\n' > shared.txt", ""},
		{"step-3", "", "Fixed."},
		{"Independently review", "cat unstaged.patch", ""},
		{"+42", "", `{"verdict":"clean"}`},
	}
	h := newHarness(t, checkProvider(t, steps, &calls, "grep -qx 42 shared.txt"))
	commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)

	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--check", "grep -qx 42 shared.txt", "--reviewer-runtime", "codex", "--correction-rounds", "1")
	original := cliJSON[checkedRequest](h, "wait", writer.RequestID)
	if original.Check == nil || original.Check.Status != "failed" || original.Review != nil {
		t.Fatalf("first request: check %+v, review %+v", original.Check, original.Review)
	}
	if command := original.Check.Commands[0]; command.ExitCode != 1 || command.Command != "grep -qx 42 shared.txt" {
		t.Fatalf("failed command = %+v", command)
	}
	if original.Correction == nil || original.Correction.Round != 1 {
		t.Fatalf("the failed check did not start a correction round: %+v", original.Correction)
	}

	fix := cliJSON[checkedRequest](h, "wait", original.Correction.Rounds[1].WriterRequestID)
	if fix.Check == nil || fix.Check.Status != "passed" || fix.Review == nil {
		t.Fatalf("correction: check %+v, review %+v", fix.Check, fix.Review)
	}
	final := cliJSON[checkedRequest](h, "wait", fix.Review.ReviewerRequestID)
	if final.Review == nil || final.Review.Status != "clean" || calls.Load() != int32(len(steps)) {
		t.Fatalf("final review %+v after %d provider turns", final.Review, calls.Load())
	}
}

// Without correction rounds the request ends with the failed check and says
// the review did not run.
func TestCLIFailedCheckWithoutRoundsEndsWithoutAReview(t *testing.T) {
	var calls atomic.Int32
	steps := []checkStep{
		{"Implement the answer", "printf '41\\n' > shared.txt", ""},
		{"step-1", "", "Implemented."},
	}
	h := newHarness(t, checkProvider(t, steps, &calls))
	commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)

	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--check", "echo compiling; echo broken >&2; exit 3", "--reviewer-runtime", "codex")
	request := cliJSON[checkedRequest](h, "wait", writer.RequestID)
	if request.Status != "completed" || request.Check == nil || request.Check.Status != "failed" || request.Review != nil {
		t.Fatalf("request = %+v, check %+v", request, request.Check)
	}
	if command := request.Check.Commands[0]; command.ExitCode != 3 || !strings.Contains(command.Output, "broken") {
		t.Fatalf("failed command = %+v", command)
	}
	if want := "stopped: check failed, the review did not run"; request.ReviewOutcome != want {
		t.Fatalf("review_outcome = %q, want %q", request.ReviewOutcome, want)
	}

	if request.Reply != "Implemented." {
		t.Fatalf("structured reply = %q, want only the worker's reply", request.Reply)
	}
	want := "Implemented.\n\n[Check failed: echo compiling; echo broken >&2; exit 3, exit 3\n" + request.Check.Commands[0].Output + "\n]"
	checkTextReplies(t, h, writer.RequestID, want)

	status := cliJSON[checkedRequest](h, "status", writer.RequestID)
	if status.ReviewOutcome != request.ReviewOutcome || status.Check == nil || status.Check.Status != "failed" || calls.Load() != int32(len(steps)) {
		t.Fatalf("status = %+v after %d provider turns", status, calls.Load())
	}
}

// A check that runs past the limit ends failed as timed out.
func TestCLICheckThatRunsPastTheLimitFailsAsTimedOut(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_CHECK_TIMEOUT", "2s")
	var calls atomic.Int32
	steps := []checkStep{
		{"Implement the answer", "printf '41\\n' > shared.txt", ""},
		{"step-1", "", "Implemented."},
	}
	h := newHarness(t, checkProvider(t, steps, &calls))
	commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)

	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--check", "sleep 60")
	request := cliJSON[checkedRequest](h, "wait", writer.RequestID)
	if request.Check == nil || request.Check.Status != "failed" || len(request.Check.Commands) != 1 || !request.Check.Commands[0].TimedOut {
		t.Fatalf("check = %+v", request.Check)
	}
}
