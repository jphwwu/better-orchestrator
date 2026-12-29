package core

import (
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestTUISnapshotObservesLiveRequestChanges(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	f.do(func(req worker.Request) { req.PromptSent() })
	id, workerID := f.receipt.RequestID, f.receipt.WorkerID
	query := TUISnapshotQuery{WorkerID: workerID}
	read := func() *TUISnapshotDelta {
		t.Helper()
		delta := f.service.TUISnapshot(query)
		if delta == nil || delta.Revision == query.Since {
			t.Fatal("visible change did not advance the revision")
		}
		query.Since, query.DetailsSince = delta.Revision, delta.Revision
		return delta
	}
	read()

	f.do(func(req worker.Request) {
		req.ObserveReply("streaming reply")
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "thought", Delta: "thinking"})
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "tool", Kind: "read", Delta: "partial"})
	})
	streaming := read()
	if streaming.Replies[id] != "streaming reply" || len(streaming.Details[id].Thinking) != 1 ||
		len(streaming.Details[id].Request.ToolGroups) != 1 || len(streaming.Outputs) != 0 {
		t.Fatal("stream update did not include the reply, thinking and tool metadata without its folded output")
	}

	key := TUIToolKey{RequestID: id, TurnID: "turn", ItemID: "tool"}
	query.Outputs = map[TUIToolKey]string{key: ""}
	expanded := read()
	if len(expanded.Outputs) != 1 || expanded.Outputs[0].Text != "partial" {
		t.Fatalf("expanded outputs = %+v", expanded.Outputs)
	}
	query.Outputs[key] = expanded.Revision
	f.do(func(req worker.Request) {
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "tool", Delta: " next"})
	})
	output := read()
	if len(output.Outputs) != 1 || output.Outputs[0].Text != "partial next" ||
		len(output.Replies)+len(output.Details)+len(output.Requests)+len(output.Workers) != 0 {
		t.Fatalf("output-only change returned unrelated data, outputs = %+v", output.Outputs)
	}
	query.Outputs[key] = output.Revision

	f.do(func(req worker.Request) {
		req.Approvals.Pending("approval", runtime.Operation{Kind: "command"}, func(runtime.Decision) error { return nil })
	})
	approval := read()
	if len(approval.Requests[id].Approvals) != 1 || approval.Workers[workerID].Status != "awaiting approval" {
		t.Fatal("blocking approval is missing from the worker or request summary")
	}
}

func TestTUISnapshotAdvancesForClockDrivenWorkerFields(t *testing.T) {
	t.Parallel()
	service := newService(t.Context(), t.TempDir(), "", "")
	const workerID, requestID = "worker-clock", "request-clock"
	now := time.Now()
	request := &requestRun{
		request:  Request{Receipt: Receipt{RequestID: requestID, WorkerID: workerID}, Status: working},
		watching: true, silent: true, stalled: true, cancelContext: t.Context(),
		lastEvent: now, stalledAt: now, modelCallStarted: now,
	}
	service.workers = []*workerRun{{
		worker: Worker{ID: workerID, Status: working, LatestRequestID: requestID, RequestIDs: []string{requestID}},
		active: request,
	}}
	service.requests[requestID] = request
	initial := service.TUISnapshot(TUISnapshotQuery{})
	before := initial.Workers[workerID]
	if before.Stalled == nil || before.ModelSilence == nil || before.ModelCall == nil {
		t.Fatal("initial worker has no stall, silence or model call clock")
	}
	// The runtime remains silent. Only the clocks advance.
	time.Sleep(time.Second)
	update := service.TUISnapshot(TUISnapshotQuery{Since: initial.Revision})
	if update == nil || update.Revision == initial.Revision {
		t.Fatal("elapsed time did not advance the revision")
	}
	after := update.Workers[workerID]
	if after.Stalled == nil || after.Stalled.Seconds <= before.Stalled.Seconds ||
		after.ModelSilence == nil || after.ModelSilence.Seconds <= before.ModelSilence.Seconds ||
		after.ModelCall == nil || after.ModelCall.AgeSeconds <= before.ModelCall.AgeSeconds {
		t.Fatalf("worker clocks did not advance: before = %+v, after = %+v", before, after)
	}
	if len(update.Requests)+len(update.Details)+len(update.Replies) != 0 {
		t.Fatal("elapsed time retransmitted request data")
	}
}

func TestTUIRequestSummaryCarriesCheckStatusOnly(t *testing.T) {
	summary := tuiRequestSummary(Request{Status: completed, Check: &CheckRun{Status: checkError, Error: "private", Commands: []CheckCommandResult{{Command: "private"}}}})
	if summary.Check == nil || summary.Check.Status != checkError || summary.Check.Error != "" || len(summary.Check.Commands) != 0 {
		t.Fatalf("check: %+v", summary.Check)
	}
}

func TestTUIRequestSummaryCarriesTheRecordedWIPWithoutHistory(t *testing.T) {
	const commit = "1234567890abcdef1234567890abcdef12345678"
	zero := 0
	summary := tuiRequestSummary(Request{
		Status: failed, WIPCommit: commit, WIPMessage: "private details",
		RequestWorktreeOutcome: RequestWorktreeOutcome{Commits: &zero},
	})
	if summary.Status != failed || summary.WIPCommit != commit || summary.WIPMessage != "" ||
		summary.Commits == nil || *summary.Commits != 0 {
		t.Fatalf("request summary: %+v", summary)
	}
}

func TestTUIKeepsUncertainTestStartWithoutLoadingToolOutput(t *testing.T) {
	f := newBundleFixture(t, "request_1")
	request := &f.requests["request_1"].request
	code := 1
	request.ToolGroups = []ToolGroup{{
		Kind: "exec", Call: "go test /privat/modul", Status: failed, ExitCode: &code, Output: "Operation not permitted",
	}}
	view := f.TUISnapshot(TUISnapshotQuery{WorkerID: request.WorkerID})
	detail := view.Details[request.RequestID].Request
	if len(detail.ToolGroups) != 1 || detail.ToolGroups[0].Output != "" || len(view.Outputs) != 0 {
		t.Fatalf("TUI loaded unexpected tool output: %+v", view)
	}
	test := detail.LatestTest()
	diagnostic, _ := detail.StepDiagnostic(detail.ToolGroups[0])
	if test == nil || test.Command != "go test" || test.Result != "unavailable" ||
		diagnostic.TestStart != TestStartUnknown || request.ToolGroups[0].Output != "Operation not permitted" {
		t.Fatalf("folded test evidence = %+v, diagnostic = %+v", test, diagnostic)
	}
}
