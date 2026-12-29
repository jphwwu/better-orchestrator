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
