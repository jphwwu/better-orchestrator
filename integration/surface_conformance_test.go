package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	matrixOwner    = "Conformance owner"
	matrixQuestion = "What output format?"
	surfaceRows    = 48
	surfaceColumns = 170
)

type surfaceFixture struct {
	*harness
	mcp *mcp.ClientSession
}

func newSurfaceFixture(h *harness) surfaceFixture {
	owner := inCodexThread(h, deliveryOwnerSession)
	return surfaceFixture{harness: owner, mcp: connectMCP(owner)}
}

func (f surfaceFixture) start(task string, options ...string) testReceipt {
	return cliJSON[testReceipt](f.harness, append([]string{
		"start", "--repo", f.repo, "--conversation-label", matrixOwner, "--task", task,
	}, options...)...)
}

// Add a lifecycle state here by giving the status pair and the facts that
// distinguish it. The CLI and MCP share this expectation. Terminal text
// records the intentional differences, such as a working request whose
// worker needs an answer.
type surfaceState struct {
	request, worker, reply string
	question, prompt       string
	approval               string
	interruptedBy          string
	sentNow                string
	terminal               []string
	terminalTask           string
}

func (f surfaceFixture) inspect(receipt testReceipt, want surfaceState) {
	f.t.Helper()
	for _, surface := range f.read(receipt) {
		if err := checkSurfaceState(surface, receipt, want); err != nil {
			f.t.Fatalf("%s: %v", surface.name, err)
		}
	}
	terminal := f.openState()
	hasState := screenHas(want.terminal...)
	terminal.expectScreen(f.t, surfaceRows, surfaceColumns,
		fmt.Sprintf("request %s (%s %q) and %q", receipt.RequestID, want.request, want.terminalTask, want.terminal),
		func(screen string) bool {
			return hasState(screen) && (want.terminalTask == "" || screenShowsRequest(screen, want.request, want.terminalTask))
		})
	terminal.detach(f.context, f.t)
	// Read again after the terminal so inspection cannot consume an event.
	for _, surface := range f.read(receipt) {
		if err := checkSurfaceState(surface, receipt, want); err != nil {
			f.t.Fatalf("%s after TUI inspection: %v", surface.name, err)
		}
	}
}

// A conversation shows multiple requests. Match the first message below each
// status header, allowing for the cancellation summary before the message.
func screenShowsRequest(screen, status, task string) bool {
	promptHeaders := []string{
		"│ ▾ Prompt · Coordinating agent · ",
		"│ ▾ Follow-up prompt · Coordinating agent · ",
		"│ Coordinating agent · ",
	}
	var requestStatus string
	for _, line := range strings.Split(screen, "\n") {
		for _, prefix := range promptHeaders {
			if _, header, found := strings.Cut(line, prefix); found {
				requestStatus, _, _ = strings.Cut(header, " ")
				break
			}
		}
		if _, message, found := strings.Cut(line, "│ │ "); found {
			if requestStatus == status && strings.TrimSpace(strings.TrimSuffix(message, "│")) == task {
				return true
			}
			requestStatus = ""
		}
	}
	return false
}

func (f surfaceFixture) openState() *terminalOutput {
	f.t.Helper()
	terminal := openTerminalAt(f.harness, surfaceRows, surfaceColumns)
	terminal.expect(f.context, f.t, matrixOwner)
	return terminal
}

type surfaceReading struct {
	name    string
	request core.CoordinatorRequest
	workers core.WorkerList
}

func (f surfaceFixture) read(receipt testReceipt) []surfaceReading {
	return []surfaceReading{
		{"CLI", cliJSON[core.CoordinatorRequest](f.harness, "status", receipt.RequestID),
			cliJSON[core.WorkerList](f.harness, "list")},
		{"MCP", mcpJSON[core.CoordinatorRequest](f.harness, f.mcp, "request_status",
			map[string]any{"request_id": receipt.RequestID}),
			mcpJSON[core.WorkerList](f.harness, f.mcp, "list_workers", map[string]any{})},
	}
}

func checkSurfaceState(got surfaceReading, receipt testReceipt, want surfaceState) error {
	r := got.request
	if r.RequestID != receipt.RequestID || r.WorkerID != receipt.WorkerID {
		return fmt.Errorf("request identity = %s/%s, want %s/%s", r.WorkerID, r.RequestID, receipt.WorkerID, receipt.RequestID)
	}
	if r.Status != want.request {
		return fmt.Errorf("request status = %q, want %q", r.Status, want.request)
	}
	if want.terminalTask != "" && r.Task != want.terminalTask {
		return fmt.Errorf("request task = %q, want %q", r.Task, want.terminalTask)
	}
	if string(r.Runtime) != receipt.Runtime {
		return fmt.Errorf("request runtime = %q, want %q", r.Runtime, receipt.Runtime)
	}
	if r.Reply != want.reply || r.Incomplete != (want.request == "canceled" || want.request == "interrupted") ||
		r.InterruptedBy != want.interruptedBy {
		return fmt.Errorf("reply, incomplete, interrupter = %q, %t, %q", r.Reply, r.Incomplete, r.InterruptedBy)
	}
	if r.AckID != "" || r.ResultRead {
		return fmt.Errorf("inspection confirmed or read a result: ack %q, read %t", r.AckID, r.ResultRead)
	}
	var messages []string
	for _, message := range r.SentNow {
		messages = append(messages, message.Text)
	}
	var expectedMessages []string
	if want.sentNow != "" {
		expectedMessages = []string{want.sentNow}
	}
	if !slices.Equal(messages, expectedMessages) {
		return fmt.Errorf("sent-now messages = %q, want %q", messages, expectedMessages)
	}
	if want.question != "" && (len(r.Questions) != 1 || r.Questions[0].ID == "" || r.Questions[0].State != want.question) {
		return fmt.Errorf("questions = %+v, want one %s question", r.Questions, want.question)
	}
	if want.approval != "" && !slices.ContainsFunc(r.Approvals, func(a core.Approval) bool {
		return a.ID != "" && a.State == want.approval
	}) {
		return fmt.Errorf("approvals = %+v, want %s", r.Approvals, want.approval)
	}
	workers := got.workers.Workers
	if len(workers) != 1 || workers[0].ID != receipt.WorkerID {
		var ids []string
		for _, w := range workers {
			ids = append(ids, w.ID)
		}
		return fmt.Errorf("worker IDs = %q, want [%q]", ids, receipt.WorkerID)
	}
	w := workers[0]
	if w.OwnerLabel != matrixOwner || w.OwnerID != "" {
		return fmt.Errorf("owner label/ID = %q/%q, want %q and hidden ID", w.OwnerLabel, w.OwnerID, matrixOwner)
	}
	if w.Status != want.worker {
		return fmt.Errorf("worker status = %q, want %q", w.Status, want.worker)
	}
	if w.PendingQuestion != want.prompt {
		return fmt.Errorf("pending question = %q, want %q", w.PendingQuestion, want.prompt)
	}
	if !slices.Contains(w.RequestIDs, receipt.RequestID) {
		return fmt.Errorf("missing request %s from worker history %v", receipt.RequestID, w.RequestIDs)
	}
	return nil
}

func (f surfaceFixture) waitStatus(receipt testReceipt, status string) {
	f.t.Helper()
	pollUntil(f.t, func() bool {
		return cliJSON[testRequest](f.harness, "status", receipt.RequestID).Status == status
	})
}

func TestSurfaceConformanceLifecycle(t *testing.T) {
	f := newSurfaceFixture(newSessionFixture(t))
	first := f.start(sendNowUnconfirmedTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](f.harness, "status", first.RequestID).Reply == partialReply
	})
	running := surfaceState{request: "working", worker: "working", reply: partialReply,
		terminal: []string{"● working", partialReply}}
	f.inspect(first, running)

	const queuedTask = "Keep this request in the queue."
	queued := cliJSON[testReceipt](f.harness, "submit", "--worker", first.WorkerID, "--task", queuedTask)
	f.inspect(queued, surfaceState{request: "queued", worker: "working", terminalTask: queuedTask,
		terminal: []string{"● working"}})

	// The scripted Codex turn deliberately withholds steering confirmation.
	// An unknown send must leave the held turn and the queue intact.
	input := map[string]any{"worker_id": first.WorkerID, "task": sendNowMessage, "delivery": "now", "submission_id": "surface-now"}
	expectMCPRequestError(f.harness, f.mcp, "submit_request", input, core.ErrSendNowUnknown.Error())
	f.inspect(first, running)
	f.inspect(queued, surfaceState{request: "queued", worker: "working", terminalTask: queuedTask})

	urgent := cliJSON[interruptReceipt](f.harness, "submit", "--worker", first.WorkerID,
		"--task", pendingQuestionTask, "--interrupt")
	if urgent.InterruptedRequestID != first.RequestID {
		t.Fatalf("interrupt receipt = %+v, want to interrupt %s", urgent, first.RequestID)
	}
	pollUntil(t, func() bool {
		q := cliJSON[core.CoordinatorRequest](f.harness, "status", urgent.RequestID).Questions
		return len(q) == 1 && q[0].State == "pending"
	})
	f.inspect(first, surfaceState{request: "canceled", worker: "awaiting answer", reply: partialReply, prompt: matrixQuestion,
		interruptedBy: urgent.RequestID, terminalTask: sendNowUnconfirmedTask})
	question := surfaceState{request: "working", worker: "awaiting answer", question: "pending", prompt: matrixQuestion, terminalTask: pendingQuestionTask,
		terminal: []string{"◉ awaiting answer", "Worker question · pending · " + matrixQuestion}}
	f.inspect(urgent.testReceipt, question)

	t.Run("mutations fail at the changed assertion", func(t *testing.T) {
		answers := f.read(urgent.testReceipt)
		cli, mcpReading := answers[0], answers[1]
		for _, mutation := range []struct {
			name, diagnostic string
			change           func(*surfaceReading)
		}{
			{"divergent MCP owner", "owner label/ID", func(r *surfaceReading) {
				r.workers.Workers[0].OwnerLabel = "Different owner"
			}},
			{"additional worker with the same owner label", "worker IDs", func(r *surfaceReading) {
				r.workers.Workers = append(r.workers.Workers, core.Worker{ID: "foreign-worker", WorkerOwner: core.WorkerOwner{OwnerLabel: matrixOwner}})
			}},
			{"missing worker ID", "request identity", func(r *surfaceReading) {
				r.request.WorkerID = ""
			}},
			{"exchanged statuses", "request status", func(r *surfaceReading) {
				r.request.Status, r.workers.Workers[0].Status = r.workers.Workers[0].Status, r.request.Status
			}},
		} {
			t.Run(mutation.name, func(t *testing.T) {
				changed := mcpReading
				changed.workers.Workers = slices.Clone(mcpReading.workers.Workers)
				mutation.change(&changed)
				if err := checkSurfaceState(changed, urgent.testReceipt, question); err == nil || !strings.HasPrefix(err.Error(), mutation.diagnostic) {
					t.Fatalf("mutation produced %v, want %q diagnostic", err, mutation.diagnostic)
				}
				if err := checkSurfaceState(cli, urgent.testReceipt, question); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("canceled header belongs to the interrupted request", func(t *testing.T) {
		legacy := "│ Coordinating agent · canceled │\n" +
			"│ Request interrupted by a new message │\n" +
			"│ │ " + sendNowUnconfirmedTask + " │\n" +
			"│ Coordinating agent · queued │\n" +
			"│ │ " + queuedTask + " │"
		sections := "│ ▾ Prompt · Coordinating agent · canceled · 14:32:19 │\n" +
			"│ │ " + sendNowUnconfirmedTask + " │\n" +
			"│ ▾ History │\n" +
			"│ Request interrupted by a new message │\n" +
			"│ ▾ Follow-up prompt · Coordinating agent · queued · 14:32:21 │\n" +
			"│ │ " + queuedTask + " │"
		for _, screen := range []string{legacy, sections} {
			if !screenShowsRequest(screen, "canceled", sendNowUnconfirmedTask) ||
				!screenShowsRequest(screen, "queued", queuedTask) || screenShowsRequest(screen, "canceled", queuedTask) {
				t.Fatalf("matched a status outside its request:\n%s", screen)
			}
		}
	})

	f.inspect(queued, surfaceState{request: "queued", worker: "awaiting answer", prompt: matrixQuestion, terminalTask: queuedTask,
		terminal: []string{"◉ awaiting answer", "Worker question · pending · " + matrixQuestion}})

	canceled := mcpJSON[core.CancelResult](f.harness, f.mcp, "cancel_worker", map[string]any{"worker_id": first.WorkerID})
	if canceled.WorkerID != first.WorkerID || len(canceled.RequestIDs) != 2 ||
		!slices.Contains(canceled.RequestIDs, queued.RequestID) || !slices.Contains(canceled.RequestIDs, urgent.RequestID) {
		t.Fatalf("cancel = %+v, want the queued and interrupting requests", canceled)
	}
	f.waitStatus(urgent.testReceipt, "canceled")
	waitForDeliveryWorkerReady(f.harness, first.WorkerID)
	f.inspect(urgent.testReceipt, surfaceState{request: "canceled", worker: "ready", question: "expired", terminalTask: pendingQuestionTask,
		terminal: []string{"Worker question · expired"}})
	f.inspect(queued, surfaceState{request: "canceled", worker: "ready", terminalTask: queuedTask})

	restarted := cliJSON[testReceipt](f.harness, "submit", "--worker", first.WorkerID, "--task", sendNowUnconfirmedTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](f.harness, "status", restarted.RequestID).Reply == partialReply
	})
	// The live delta can precede the coalesced history write.
	(&writerFixture{t: t, h: f.harness}).waitDurable(restarted.RequestID, partialReply)
	f.crash()
	f.startService()
	f.mcp = connectMCP(f.harness)
	f.inspect(restarted, surfaceState{request: "interrupted", worker: "ready", reply: partialReply,
		terminal: []string{"Coordinating agent · interrupted", partialReply}})

	completed := mcpJSON[testReceipt](f.harness, f.mcp, "submit_request",
		map[string]any{"worker_id": first.WorkerID, "task": independent})
	f.waitStatus(completed, "completed")
	waitForDeliveryWorkerReady(f.harness, first.WorkerID)
	f.inspect(completed, surfaceState{request: "completed", worker: "ready", reply: "Independent session ready.",
		terminal: []string{"Coordinating agent · completed", "Independent session ready.", "Worker reply · unread"}})
}

func TestSurfaceConformanceDelivery(t *testing.T) {
	f := newSurfaceFixture(newSessionFixture(t))
	receipt := f.start(independent)
	f.waitStatus(receipt, "completed")
	waitForDeliveryWorkerReady(f.harness, receipt.WorkerID)
	want := surfaceState{request: "completed", worker: "ready", reply: "Independent session ready.",
		terminal: []string{"Worker reply · unread", "Independent session ready."}}
	f.inspect(receipt, want)

	// The first receiver exited before receiving bytes. Start a CLI reader
	// that leaves its response unread while MCP asks for the same result.
	loseTargetedDelivery(t, f.harness, "wait", receipt.RequestID)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	cmd := f.command("wait", receipt.RequestID)
	cmd.Stdout = writer
	err = cmd.Start()
	writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	args := map[string]any{"request_id": receipt.RequestID}
	first := mcpJSON[core.CoordinatorRequest](f.harness, f.mcp, "wait_for_reply", args)
	if first.AckID == "" || first.RequestID != receipt.RequestID || first.Status != want.request || first.Reply != want.reply {
		t.Fatalf("delivery after broken pipe = %+v", first)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	var late core.CoordinatorRequest
	if err := json.Unmarshal(output, &late); err != nil {
		t.Fatalf("decode late reader: %v", err)
	}
	if late.AckID != first.AckID || late.RequestID != first.RequestID || late.Reply != first.Reply {
		t.Fatalf("late receiver changed delivery %s: %+v", first.AckID, late)
	}

	other := inCodexThread(f.harness, deliveryOtherSession)
	expectMCPRequestError(other, connectMCP(other), "ack_delivery", map[string]any{"ack_id": first.AckID}, "never given that ack ID")
	f.inspect(receipt, want)
	if replay := cliJSON[core.CoordinatorRequest](f.harness, "wait", receipt.RequestID); replay.AckID != first.AckID {
		t.Fatalf("inspection or foreign ack changed the pending delivery: %+v", replay)
	}

	// The receiver accepted, but exits before getting the ack response.
	// Check durable confirmation before retrying so a retry cannot hide its loss.
	loseTargetedDelivery(t, f.harness, "ack", first.AckID)
	f.crash()
	f.startService()
	f.mcp = connectMCP(f.harness)
	if after := cliJSON[core.CoordinatorRequest](f.harness, "wait", receipt.RequestID); after.AckID != "" || after.RequestID != receipt.RequestID {
		t.Fatalf("targeted lookup after ack = %+v", after)
	}
	ack := mcpJSON[core.DeliveryAck](f.harness, f.mcp, "ack_delivery", map[string]any{"ack_id": first.AckID})
	if ack.AckID != first.AckID {
		t.Fatalf("ack replay = %+v, want %s", ack, first.AckID)
	}
	f.inspect(receipt, want)
	later := cliJSON[testReceipt](f.harness, "submit", "--worker", receipt.WorkerID, "--task", independent)
	f.waitStatus(later, "completed")
	requireDelivery(t, waitAny(f.harness).requests(t), later, "completed")
}

func TestSurfaceConformanceApproval(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "")
	f := newSurfaceFixture(newHarness(t, http.NotFoundHandler()))
	commitInitialFile(f.harness)
	receipt := f.start("Request approval.", "--role", "writing", "--ask-approvals")
	pollUntil(t, func() bool {
		r := cliJSON[core.CoordinatorRequest](f.harness, "status", receipt.RequestID)
		return slices.ContainsFunc(r.Approvals, func(a core.Approval) bool { return a.State == "pending" })
	})
	f.inspect(receipt, surfaceState{request: "working", worker: "awaiting approval", approval: "pending",
		terminal: []string{"◉ awaiting approval", "F4 review"}})

	terminal := f.openState()
	terminal.expect(f.context, t, "F4 review")
	terminal.typeKeys(t, "OS")
	terminal.expect(f.context, t, "Update fixture")
	terminal.typeKeys(t, "a")
	terminal.expect(f.context, t, "Scope verified")
	terminal.detach(f.context, t)
	f.waitStatus(receipt, "completed")
	waitForDeliveryWorkerReady(f.harness, receipt.WorkerID)
	f.inspect(receipt, surfaceState{request: "completed", worker: "ready", reply: "Scope verified", approval: "allowed",
		terminal: []string{"Worker reply · unread", "Scope verified"}})
}

// Evidence rows are independent of reply text. In particular, "passed" has
// to be qualified by its revision, and "clean" by its reviewer evidence.
type evidenceState struct {
	check, match, review, next, blocker string
	ready, reviewVerified               bool
}

func (f surfaceFixture) inspectEvidence(receipt testReceipt, want evidenceState) core.RequestChanges {
	f.t.Helper()
	cli := cliJSON[core.RequestChanges](f.harness, "changes", receipt.RequestID)
	tool := mcpJSON[core.RequestChanges](f.harness, f.mcp, "request_changes", map[string]any{"request_id": receipt.RequestID})
	if !reflect.DeepEqual(cli, tool) {
		f.t.Fatalf("CLI and MCP inspection disagree:\n%+v\n%+v", cli, tool)
	}
	if cli.RequestID != receipt.RequestID || cli.WorkerID != receipt.WorkerID || cli.RequestStatus != "completed" ||
		cli.Check == nil || cli.Check.Status != want.check {
		f.t.Fatalf("inspection identity, completion or check: %+v, want %+v with check %q", cli, receipt, want.check)
	}
	for _, reading := range f.read(receipt) {
		var listedCheck string
		for _, w := range reading.workers.Workers {
			if w.ID == receipt.WorkerID {
				listedCheck = w.LatestCheckStatus
			}
		}
		if r := reading.request; r.Check == nil || r.Check.Status != want.check || r.AckID != "" || r.ResultRead || listedCheck != want.check {
			f.t.Fatalf("%s list or status lost the check or consumed the result: %+v", reading.name, reading)
		}
	}
	if a := cli.Acceptance; a.Ready != want.ready || a.CheckMatch != want.match || a.ReviewVerified != want.reviewVerified ||
		a.NextAction != want.next || (want.blocker != "" && !slices.Contains(a.Blockers, want.blocker)) {
		f.t.Fatalf("acceptance = %+v, want %+v", a, want)
	}
	if want.review != "" && (cli.Review == nil || cli.Review.Status != want.review) {
		f.t.Fatalf("review = %+v, want %s", cli.Review, want.review)
	}

	terminal := f.openState()
	terminal.expect(f.context, f.t, "F10 changes")
	terminal.typeKeys(f.t, "[21~")
	state := "blocked"
	if want.ready {
		state = "ready for manual decision"
	}
	header := "Acceptance · " + state + " · Request " + receipt.RequestID + " · completed"
	terminal.expectScreen(f.t, surfaceRows, surfaceColumns, header, screenHas(header))
	terminal.expect(f.context, f.t, "Check "+want.check+" (revision "+want.match+")")
	terminal.expect(f.context, f.t, "Next · "+want.next)
	if want.review != "" {
		reviewMatch := "unverified"
		if want.reviewVerified {
			reviewMatch = "verified"
		}
		terminal.expect(f.context, f.t, "Review "+want.review+" ("+reviewMatch+")")
	}
	if want.blocker != "" {
		terminal.expect(f.context, f.t, want.blocker)
	}
	terminal.detach(f.context, f.t)
	// A targeted wait offers an ack only while this result is still pending.
	delivery := cliJSON[core.CoordinatorRequest](f.harness, "wait", receipt.RequestID, "--timeout", "2")
	if delivery.RequestID != receipt.RequestID || delivery.WorkerID != receipt.WorkerID ||
		delivery.Status != "completed" || delivery.WaitTimedOut || delivery.AckID == "" || delivery.ResultRead {
		f.t.Fatalf("result after F10 inspection is no longer pending and unread: %+v", delivery)
	}
	return cli
}

func TestSurfaceConformanceEvidence(t *testing.T) {
	f := newSurfaceFixture(newSessionFixture(t))
	commitInitialFile(f.harness)
	receipt := f.start(independent, "--role", "writing", "--check", "true", "--commit", "never")
	f.waitStatus(receipt, "completed")
	waitForDeliveryWorkerReady(f.harness, receipt.WorkerID)

	const decide = "Confirm test coverage and inspect the diff before accepting."
	checked := f.inspectEvidence(receipt, evidenceState{check: "passed", match: "verified", next: decide, ready: true})

	// Give the independent reviewer a committed diff and record a check of it.
	writeTestFile(t, filepath.Join(checked.Worktree.Path, "shared.txt"), "Reviewed content.\n")
	gitInCheckout(f.harness, checked.Worktree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"commit", "-am", "Prepare the review fixture")
	receipt = cliJSON[testReceipt](f.harness, "submit", "--worker", receipt.WorkerID, "--task", independent)
	f.waitStatus(receipt, "completed")
	waitForDeliveryWorkerReady(f.harness, receipt.WorkerID)

	reviewer := cliJSON[testReceipt](f.harness, "review", receipt.RequestID, "--reviewer-runtime", "codex")
	f.waitStatus(reviewer, "completed")
	verified := f.inspectEvidence(receipt, evidenceState{
		check: "passed", match: "verified", review: "clean", next: decide, ready: true, reviewVerified: true,
	})
	if verified.Review.ReviewerRequestID != reviewer.RequestID {
		t.Fatalf("review inspected %s, want %s", verified.Review.ReviewerRequestID, reviewer.RequestID)
	}

	// Simulate older history that recorded a pass but did not record its tree.
	f.crash()
	record := filepath.Join(f.stateDir, receipt.RequestID+".json")
	check := *verified.Check
	check.Revision.Tree = ""
	data, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	editHistorySection(t, record, "request", func(fields map[string]json.RawMessage) {
		fields["check"] = data
	})
	f.startService()
	waitForWriterInspection(f.harness, receipt.RequestID)
	f.mcp = connectMCP(f.harness)
	f.inspectEvidence(receipt, evidenceState{
		check: "passed", match: "unverified", review: "clean", reviewVerified: false,
		next: "Inspect check details in status and run a new checked writer request.", blocker: "check revision unverified",
	})

	// Restore the check and advance HEAD without changing file content.
	f.crash()
	data, err = json.Marshal(verified.Check)
	if err != nil {
		t.Fatal(err)
	}
	editHistorySection(t, record, "request", func(fields map[string]json.RawMessage) {
		fields["check"] = data
	})
	moveAcceptanceHead(f.harness, verified.Worktree.Path)
	f.startService()
	waitForWriterInspection(f.harness, receipt.RequestID)
	f.mcp = connectMCP(f.harness)
	f.inspectEvidence(receipt, evidenceState{
		check: "passed", match: "stale", review: "clean",
		next: "Check the current revision in a new writer request.", blocker: "review revision stale or unverified",
	})

	// An unknown request state is set aside on recovery. It remains visible
	// for inspection without admitting the worker or offering acceptance.
	f.crash()
	const unknown = "future-state"
	editHistorySection(t, record, "request", func(fields map[string]json.RawMessage) {
		fields["status"] = json.RawMessage(`"future-state"`)
	})
	f.startService()
	f.mcp = connectMCP(f.harness)
	for _, reading := range f.read(receipt) {
		if reading.request.Status != unknown || reading.request.AckID != "" || !reading.request.WorkerClosed ||
			slices.ContainsFunc(reading.workers.Workers, func(w core.Worker) bool { return w.ID == receipt.WorkerID }) {
			t.Fatalf("%s promoted unknown status: %+v", reading.name, reading)
		}
	}
	stdout, stderr, err := cliOutput(f.harness, "changes", receipt.RequestID)
	if err == nil || stdout != "" || !strings.Contains(stderr, "request has not finished") {
		t.Fatalf("CLI changes for unknown state = %v, stdout %q, stderr %q", err, stdout, stderr)
	}
	expectMCPRequestError(f.harness, f.mcp, "request_changes", map[string]any{"request_id": receipt.RequestID}, "request has not finished")
	terminal := openTerminalAt(f.harness, 48, 170)
	terminal.expect(f.context, t, "Not restored: "+receipt.WorkerID+" (unknown status")
	terminal.detach(f.context, t)
}

func TestSurfaceConformanceCopilotSendNow(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copilottest.Install(t, executable)
	f := newSurfaceFixture(newSessionFixture(t))

	// A Copilot writer cannot request approval. The Codex approval row
	// exercises the corresponding action through the terminal.
	const refusal = "Copilot CLI workers cannot ask for approvals because an answer cannot change what the sandbox allows"
	args := map[string]any{"runtime": "copilot", "role": "writing"}
	cli := cliJSON[core.RuntimeCapabilityReport](f.harness, "capabilities", "--runtime", "copilot", "--role", "writing")
	tool := mcpJSON[core.RuntimeCapabilityReport](f.harness, f.mcp, "runtime_capabilities", args)
	for _, report := range []core.RuntimeCapabilityReport{cli, tool} {
		_, capabilities := capabilityOf(t, report, core.RuntimeCopilot, "writing")
		if capabilities.Approvals.Support != worker.Unsupported || capabilities.Approvals.Reason != refusal {
			t.Fatalf("Copilot approval capability = %+v, want refusal %q", capabilities.Approvals, refusal)
		}
	}

	first := f.start(copilottest.WaitTask, "--runtime", "copilot", "--model", "gpt-6.2-sol")
	pollUntil(t, func() bool {
		return cliJSON[testRequest](f.harness, "status", first.RequestID).Reply == "Waiting."
	})
	f.inspect(first, surfaceState{request: "working", worker: "working", reply: "Waiting.",
		terminal: []string{"● working", "Waiting."}})

	// Unlike the Codex schedule above, this ACP fixture confirms the message
	// and folds the reply into the original request.
	message := "Also check the docs. " + copilottest.FinishMessage
	input := map[string]any{"worker_id": first.WorkerID, "task": message, "delivery": "now", "submission_id": "copilot-now"}
	got := mcpJSON[sendNowReceipt](f.harness, f.mcp, "submit_request", input)
	if got.testReceipt != first || !got.SentIntoRunningRequest {
		t.Fatalf("confirmed send now = %+v, want original request %+v", got, first)
	}
	f.waitStatus(first, "completed")
	waitForDeliveryWorkerReady(f.harness, first.WorkerID)
	replay := cliJSON[sendNowReceipt](f.harness, "submit", "--worker", first.WorkerID,
		"--task", message, "--now", "--submission-id", "copilot-now")
	if replay != got {
		t.Fatalf("CLI replay = %+v, want %+v", replay, got)
	}
	reply := "Waiting. Also: " + message
	f.inspect(first, surfaceState{request: "completed", worker: "ready", reply: reply, sentNow: message,
		terminal: []string{"Coordinating agent · completed", "Worker reply · unread", reply}})
	for _, reading := range f.read(first) {
		if workers := reading.workers.Workers; len(workers) != 1 || !slices.Equal(workers[0].RequestIDs, []string{first.RequestID}) {
			t.Fatalf("%s created a request for the confirmed message or replay: %+v", reading.name, workers)
		}
	}
}

func TestSurfaceConformanceOlderDelivery(t *testing.T) {
	old := olderBinary(t)
	t.Run("older receiver", func(t *testing.T) {
		f := newSurfaceFixture(newSessionFixture(t))
		receipt := f.start(independent)
		f.waitStatus(receipt, "completed")
		client := withBinary(f.harness, old)
		refusal := olderWaitForReply(client, connectMCP(client), receipt.RequestID)
		requireOlderClientRefused(t, refusal.IsError, toolText(refusal))
		wait := mcpJSON[core.CoordinatorRequest](f.harness, f.mcp, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
		if wait.RequestID != receipt.RequestID || wait.Status != "completed" || wait.AckID == "" {
			t.Fatalf("older receiver consumed delivery: %+v", wait)
		}
	})
	t.Run("older sender", func(t *testing.T) {
		h := newSessionFixture(t)
		h.crash()
		service := withBinary(h, old)
		service.startService()
		f := newSurfaceFixture(h)
		receipt := f.start(independent)
		waitForDeliveryWorkerReady(f.harness, receipt.WorkerID)
		expectMCPRequestError(f.harness, f.mcp, "wait_for_reply", map[string]any{"request_id": receipt.RequestID},
			"better-orchestrator update")
		// The refusal must happen before the old service hands over the result.
		legacy := waitAny(withBinary(f.harness, old))
		if legacy.err != nil || !strings.Contains(string(legacy.output), receipt.RequestID) {
			t.Fatalf("older service lost the pending result: %v, %s", legacy.err, legacy.output)
		}
	})
}
