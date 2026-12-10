package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const diagnoseSecret = "tool-output-secret-9917"

func diagnoseSteps() []runtime.ToolUpdate {
	output := "token=" + diagnoseSecret
	exitCode := 1
	return []runtime.ToolUpdate{
		{TurnID: "1", ItemID: "step-1", Kind: "exec", Call: "go test ./...", FullCommand: "go test ./... --token " + diagnoseSecret},
		{TurnID: "1", ItemID: "step-1", Status: "failed", ExitCode: &exitCode, Output: &output},
	}
}

func (f *recordFixture) writeServiceLog(lines ...string) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(f.root, "service.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		f.Fatal(err)
	}
}

func (f *recordFixture) diagnosis() Diagnosis {
	f.Helper()
	diagnosis, err := f.Diagnose(f.receipt.RequestID)
	if err != nil {
		f.Fatal(err)
	}
	return diagnosis
}

func timelineKinds(diagnosis Diagnosis) string {
	kinds := make([]string, 0, len(diagnosis.Timeline))
	for _, event := range diagnosis.Timeline {
		kinds = append(kinds, event.Kind)
	}
	return strings.Join(kinds, ",")
}

// A canceled request's diagnosis holds the timeline from the records, the
// service log lines of the request and the path of the runtime's record.
func TestDiagnosisOfACanceledRequestShowsTimelineLogAndSessionRecord(t *testing.T) {
	var exports []string
	f := startRecordFixtureFor(t, RuntimeOpenCode, 0, diagnoseSteps(), exportInto(`{"messages":[]}`, &exports))
	id := f.receipt.RequestID
	f.writeServiceLog(
		"2026/12/10 11:00:00 other request line",
		"2026/12/10 11:00:01 worker "+f.receipt.WorkerID+", request "+id+": OpenCode resume sent after an interrupted turn: 2 tool results, session ses_1",
		"2026/12/10 11:00:02 worker "+f.receipt.WorkerID+", request req-other: unrelated",
	)
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	f.finished()

	diagnosis := f.diagnosis()

	if diagnosis.RequestID != id || diagnosis.Status != canceled || diagnosis.Runtime != RuntimeOpenCode {
		t.Fatalf("diagnosis = %+v", diagnosis)
	}
	if kinds := timelineKinds(diagnosis); kinds != "request,step,cancel,runtime_record,finish" {
		t.Fatalf("timeline kinds = %s (%+v)", kinds, diagnosis.Timeline)
	}
	var step DiagnosisEvent
	for _, event := range diagnosis.Timeline {
		if event.Kind == "step" {
			step = event
		}
	}
	if !strings.Contains(step.Text, "exec") || !strings.Contains(step.Text, "go test ./...") || !strings.Contains(step.Text, "failed") || step.At.IsZero() {
		t.Fatalf("step = %+v", step)
	}
	if len(diagnosis.LogLines) != 1 || !strings.Contains(diagnosis.LogLines[0], "resume sent") {
		t.Fatalf("log lines = %q, want the resume line and the lines the service wrote for the request", diagnosis.LogLines)
	}
	record := diagnosis.SessionRecord
	if record.Kind != worker.RecordExport || record.Path != filepath.Join(f.root, "runtime-records", id+".json") || !record.Exists || record.SizeBytes == 0 {
		t.Fatalf("session record = %+v", record)
	}
	if diagnosis.RuntimeLog == nil || diagnosis.RuntimeLog.Path != "/runtime/log" {
		t.Fatalf("runtime log = %+v", diagnosis.RuntimeLog)
	}
}

// Tool output stays out of the answer: the service cannot recognise an
// arbitrary secret in it. A step shows with kind, title, status and time.
func TestDiagnosisShowsNoToolOutput(t *testing.T) {
	var exports []string
	f := startRecordFixtureFor(t, RuntimeOpenCode, 0, diagnoseSteps(), exportInto("{}", &exports))
	f.writeServiceLog("2026/12/10 11:00:01 request " + f.receipt.RequestID + ": ran")
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	f.finished()

	data, err := json.Marshal(f.diagnosis())
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(data), diagnoseSecret) {
		t.Fatalf("the diagnosis holds tool output: %s", data)
	}
}

func TestDiagnosisOfAnUnknownRequestSaysSo(t *testing.T) {
	f := startRecordFixture(t, nil)

	_, err := f.Diagnose("req-unknown")

	if !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("diagnose of an unknown request = %v", err)
	}
}

// A request that stalls shows the stall in its timeline while it works, and
// says that its runtime record comes once it is canceled, restarted or fails.
func TestDiagnosisOfAStalledRequestShowsTheStall(t *testing.T) {
	var exports []string
	f := startRecordFixtureFor(t, RuntimeOpenCode, 30*time.Millisecond, nil, exportInto("{}", &exports))
	deadline := time.Now().Add(5 * time.Second)
	for status, _ := f.Status(f.receipt.RequestID); status.Stalled == nil; status, _ = f.Status(f.receipt.RequestID) {
		if time.Now().After(deadline) {
			t.Fatal("the request did not stall")
		}
		time.Sleep(5 * time.Millisecond)
	}

	diagnosis := f.diagnosis()

	// The service log has the stall too, since a stall that was never read
	// leaves nothing else once the request is canceled.
	if !strings.Contains(f.logged.String(), "request "+f.receipt.RequestID+" (worker "+f.receipt.WorkerID+") stalled") {
		t.Fatalf("service log = %q", f.logged.String())
	}
	if kinds := timelineKinds(diagnosis); !strings.Contains(kinds, "stall") {
		t.Fatalf("timeline kinds = %s", kinds)
	}
	if record := diagnosis.SessionRecord; record.Kind != "none" || !strings.Contains(record.Note, "canceled, restarted or fails") {
		t.Fatalf("session record = %+v", record)
	}
}

// Codex threads are ephemeral by design: the answer says that no runtime
// record exists and shows the service's own records.
func TestDiagnosisOfACodexRequestSaysThereIsNoRuntimeRecord(t *testing.T) {
	f := startRecordFixture(t, nil)
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	f.finished()

	diagnosis := f.diagnosis()

	if record := diagnosis.SessionRecord; record.Kind != "none" || record.Path != "" || !strings.Contains(record.Note, "no runtime record") {
		t.Fatalf("session record = %+v", record)
	}
	if kinds := timelineKinds(diagnosis); kinds != "request,cancel,finish" {
		t.Fatalf("timeline kinds = %s", kinds)
	}
}

// A record that is gone is reported, with why exports go.
func TestDiagnosisReportsAnExportThatWasRemoved(t *testing.T) {
	var exports []string
	f := startRecordFixtureFor(t, RuntimeOpenCode, 0, nil, exportInto("{}", &exports))
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	path := f.finished().RuntimeRecord.Path
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	record := f.diagnosis().SessionRecord

	if record.Path != path || record.Exists || !strings.Contains(record.Note, "7 days") {
		t.Fatalf("session record = %+v", record)
	}
}

// An export that failed says why there is none.
func TestDiagnosisSaysWhyThereIsNoExport(t *testing.T) {
	f := startRecordFixtureFor(t, RuntimeOpenCode, 0, nil, func(context.Context, string, string) (worker.RuntimeRecord, error) {
		return worker.RuntimeRecord{Kind: worker.RecordExport}, errors.New("opencode session export timed out after 10s")
	})
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	f.finished()

	record := f.diagnosis().SessionRecord

	if record.Kind != worker.RecordExport || record.Path != "" || !strings.Contains(record.Error, "timed out after 10s") {
		t.Fatalf("session record = %+v", record)
	}
}
