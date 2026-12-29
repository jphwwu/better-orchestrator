package core

import (
	"context"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestTUITaskLabelDoesNotExposePromptText(t *testing.T) {
	for _, tc := range []struct{ task, want string }{
		{"# Resolve sync conflicts\nPassword: a-private-detail", "Resolve sync conflicts"},
		{"Request revision: cd50cc6\n\nReview the inbox filter", "Review the inbox filter"},
		{"Fix the inbox filter for /private/customers.txt", "Fix the inbox filter"},
		{"Review files ghp_12345678901234567890", "Review files"},
		{"Doppelte Termine finden", "Doppelte Termine finden"},
		{"Prüfe die Termine /private/example", "Prüfe die Termine"},
		{"Tastenhilfe kürzen", "Tastenhilfe kürzen"},
		{"Prüfe einen vertraulichen Kundennamen", ""},
		{"Implement account data for a named customer", ""},
		{"https://example.test/secret?token=abcd", ""},
		{"Review \x1b[31mconfidential\x1b[0m", ""},
	} {
		if got := tuiTaskLabel(tc.task); got != tc.want {
			t.Errorf("tuiTaskLabel(%q) = %q, want %q", tc.task, got, tc.want)
		}
	}
}

func TestTUIWorkerActivityFollowsActiveRequestAcrossCancelAndLateEvents(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	var old worker.Request
	f.do(func(req worker.Request) {
		old = req
		req.PromptSent()
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "test", Kind: "exec", Status: "running",
			Activity: "Running go test", Call: "go test ./...", FullCommand: "go test ./..."})
	})
	id, workerID := f.receipt.RequestID, f.receipt.WorkerID
	queued, err := f.service.Submit(SubmitInput{WorkerID: workerID, Task: "Fix the inbox filter"}, User)
	if err != nil {
		t.Fatal(err)
	}
	initial := f.service.TUISnapshot(TUISnapshotQuery{})
	w := initial.Workers[workerID]
	row := w.ListActivity
	if w.LatestRequestID != queued.RequestID || row == nil || row.RequestID != id || row.Task != "Review the code" ||
		row.TestStartedAt.IsZero() || row.ObservedAt.IsZero() || w.ModelSilence != nil ||
		len(initial.Details) != 0 || len(initial.Outputs) != 0 {
		t.Fatalf("unselected worker with running test and queued next request = %+v", row)
	}
	other := f.service.TUISnapshot(TUISnapshotQuery{WorkerID: workerID})
	if other == nil || other.Workers[workerID].ListActivity == nil || *other.Workers[workerID].ListActivity != *row {
		t.Fatal("the selected reader did not receive the same worker evidence")
	}
	if _, err := f.service.Cancel(workerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, canceled := range []string{id, queued.RequestID} {
		if result, err := f.service.Wait(ctx, canceled); err != nil || result.Status != "canceled" || result.ResultRead {
			t.Fatalf("request %s after cancellation = %q, read %t, %v", canceled, result.Status, result.ResultRead, err)
		}
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: workerID, Task: "Check the inbox"}, User)
	if err != nil {
		t.Fatal(err)
	}
	waiting := f.service.TUISnapshot(TUISnapshotQuery{}).Workers[workerID]
	if row := waiting.ListActivity; row == nil || row.RequestID != next.RequestID || !row.TestStartedAt.IsZero() ||
		waiting.LatestActivity != "Starting request" || waiting.ModelSilence != nil {
		t.Fatalf("follow-up before its first runtime event = %+v %q", row, waiting.LatestActivity)
	}
	f.do(func(req worker.Request) {
		req.PromptSent()
		req.ObserveTool(runtime.ToolUpdate{Activity: "Reading filter configuration"})
	})
	old.ObserveTool(runtime.ToolUpdate{Activity: "Old reconnect notification"})
	for _, prior := range []*TUISnapshotDelta{initial, other} {
		current := f.service.TUISnapshot(TUISnapshotQuery{Since: prior.Revision})
		if current == nil {
			t.Fatal("reader missed the follow-up")
		}
		w := current.Workers[workerID]
		row := w.ListActivity
		if row == nil || row.RequestID != next.RequestID || row.Task != "Check the inbox" ||
			!row.TestStartedAt.IsZero() || row.ObservedAt.IsZero() || w.LatestActivity != "Reading filter configuration" {
			t.Fatalf("follow-up activity = %+v %q", row, w.LatestActivity)
		}
	}
}

func TestTUIWorkerActivityRecordsToolCompletionWhileRequestKeepsWorking(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	const turn, item = "turn", "check"
	id, workerID := f.receipt.RequestID, f.receipt.WorkerID
	key := TUIToolKey{RequestID: id, TurnID: turn, ItemID: item}
	query := TUISnapshotQuery{WorkerID: workerID, Outputs: map[TUIToolKey]string{key: ""}}
	send := func(update runtime.ToolUpdate) {
		f.do(func(req worker.Request) {
			req.ObserveEvent()
			update.TurnID, update.ItemID = turn, item
			req.ObserveTool(update)
		})
	}
	f.do(func(req worker.Request) { req.PromptSent() })
	start := runtime.ToolUpdate{Kind: "exec", Call: "cat timing.log", Activity: "Running cat timing.log", Status: toolRunning}
	send(start)
	first := f.service.TUISnapshot(query)
	before := first.Workers[workerID]
	if before.LatestActivity != start.Activity || before.ListActivity == nil || before.ListActivity.ObservedAt.IsZero() {
		t.Fatalf("activity after start = %+v", before)
	}
	query.Since, query.DetailsSince, query.Outputs[key] = first.Revision, first.Revision, first.Revision
	zero := 0
	finish := start
	finish.Status, finish.ExitCode = completed, &zero
	send(finish)
	update := f.service.TUISnapshot(query)
	if update == nil {
		t.Fatal("completion did not advance the snapshot")
	}
	after := update.Workers[workerID]
	group := update.Details[id].Request.ToolGroups[0]
	if after.Status != working || after.LatestActivity != "Finished: cat timing.log" || after.ListActivity == nil ||
		!after.ListActivity.ObservedAt.After(before.ListActivity.ObservedAt) ||
		group.Status != completed || group.Outcome != OutcomeRan || group.ExitCode == nil || *group.ExitCode != 0 {
		t.Fatalf("activity after completion = %+v, step = %+v", after, group)
	}

	query.Since, query.DetailsSince, query.Outputs[key] = update.Revision, update.Revision, update.Revision
	send(runtime.ToolUpdate{Delta: "late output\n"})
	late := f.service.TUISnapshot(query)
	if late == nil || len(late.Workers) != 0 || len(late.Outputs) != 1 || late.Outputs[0].Text != "late output\n" {
		t.Fatalf("late output update = %+v", late)
	}
	full := f.service.Snapshot()
	w := full.Workers[0]
	r := full.Requests[id]
	if w.LatestActivity != after.LatestActivity || w.ListActivity == nil || *w.ListActivity != *after.ListActivity ||
		r.Status != working || r.ToolGroups[0].Output != "late output\n" {
		t.Fatalf("full snapshot after late output = %+v, request = %+v", w, r)
	}

	send(start)
	if got := f.service.Snapshot().Workers[0].LatestActivity; got != after.LatestActivity {
		t.Fatalf("a repeated start revived the finished command: %s", got)
	}
	send(runtime.ToolUpdate{Kind: "exec", Call: "grep slow timing.log", Status: toolRunning, Activity: "Running grep slow timing.log"})
	next := f.service.Snapshot()
	step := next.Requests[id].ToolGroups[0]
	if next.Workers[0].LatestActivity != "Running grep slow timing.log" || step.Status != toolRunning ||
		step.Output != "" || step.ExitCode != nil || step.TestedRevision != (RequestRevision{}) {
		t.Fatalf("reused item kept evidence from the previous command: %+v", step)
	}
}

func TestTUIWorkerActivityKeepsParallelRunningTestAndRecordedFailure(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	const command = "go test -run fixture-private-secret"
	f.do(func(req worker.Request) {
		req.PromptSent()
		req.ProtectOutput([]string{"fixture-private-secret"})
	})
	send := func(update runtime.ToolUpdate) {
		f.do(func(req worker.Request) {
			req.ObserveEvent()
			update.TurnID = "turn"
			req.ObserveTool(update)
		})
	}
	send(runtime.ToolUpdate{ItemID: "test", Kind: "exec", Call: command, Activity: "Running " + command, Status: toolRunning})
	read := func() (Worker, Request) {
		t.Helper()
		snapshot := f.service.Snapshot()
		w, r := snapshot.Workers[0], snapshot.Requests[f.receipt.RequestID]
		if w.Status != working || w.ListActivity == nil || r.Status != working {
			t.Fatalf("request should still be working, worker = %+v, request status = %q", w, r.Status)
		}
		return w, r
	}
	test, _ := read()
	if test.ListActivity.TestStartedAt.IsZero() || test.ListActivity.ObservedAt.IsZero() ||
		test.LatestActivity != "Running go test -run [redacted]" {
		t.Fatalf("running test = %+v", test)
	}

	send(runtime.ToolUpdate{ItemID: "other", Kind: "exec", Call: "cat timing.log", Activity: "Running cat timing.log", Status: toolRunning})
	send(runtime.ToolUpdate{ItemID: "other", Status: completed})
	send(runtime.ToolUpdate{ItemID: "other", Delta: "late output\n"})
	parallel, r := read()
	if parallel.LatestActivity != test.LatestActivity || *parallel.ListActivity != *test.ListActivity ||
		r.ToolGroups[0].Status != toolRunning || r.ToolGroups[1].Status != completed ||
		r.ToolGroups[1].Outcome != OutcomeRan || r.ToolGroups[1].Output != "late output\n" {
		t.Fatalf("parallel activity = %+v, tools = %+v", parallel, r.ToolGroups)
	}

	nonzero := 7
	send(runtime.ToolUpdate{ItemID: "test", Status: completed, ExitCode: &nonzero})
	failed, r := read()
	if failed.LatestActivity != "Failed: go test -run [redacted]" || !failed.ListActivity.TestStartedAt.IsZero() ||
		!failed.ListActivity.ObservedAt.After(test.ListActivity.ObservedAt) || r.ToolGroups[0].Outcome != OutcomeFailed {
		t.Fatalf("failed test activity = %+v, tools = %+v", failed, r.ToolGroups)
	}
	send(runtime.ToolUpdate{ItemID: "test", Status: completed})
	send(runtime.ToolUpdate{ItemID: "test", Kind: "exec", Call: "cat timing.log", Activity: "Running cat timing.log", Delta: "fixture-private-"})
	send(runtime.ToolUpdate{ItemID: "test", Delta: "secret\n"})
	later, r := read()
	group := r.ToolGroups[0]
	if later.LatestActivity != failed.LatestActivity || *later.ListActivity != *failed.ListActivity ||
		group.Call != "go test -run [redacted]" || group.ExitCode == nil || *group.ExitCode != nonzero ||
		group.Outcome != OutcomeFailed || group.Output != "[redacted]\n" {
		t.Fatalf("end after sparse update and late output = %+v, step = %+v", later, group)
	}
}
