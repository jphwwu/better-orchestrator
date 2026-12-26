package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestDiagnosticSecretsLiveHistoryAndApproval(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	id, workerID := f.receipt.RequestID, f.receipt.WorkerID
	const prefix, suffix = "fragNorth", "fragSouth"
	const command = "curl -H 'Authorization: Bearer " + prefix + suffix + "' https://fixture.invalid"
	check := func(surface string, view any) {
		t.Helper()
		data, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		redacttest.Check(t, surface, string(data), "fixture-control", prefix, suffix, "p4Z", "v8K")
	}
	record := func() {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(f.service.stateDir, id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		check("checkpoint", json.RawMessage(data))
	}
	query := TUISnapshotQuery{WorkerID: workerID, Outputs: map[TUIToolKey]string{{RequestID: id, TurnID: "turn", ItemID: "tool"}: ""}}
	f.do(func(req worker.Request) {
		req.ProtectOutput([]string{prefix + suffix, "p4Z"})
		req.ObserveReply("fixture-control " + prefix)
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "tool", Kind: "exec", Call: command, FullCommand: command, Activity: command, Delta: "fixture-control " + prefix, Status: "running"})
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "thought", Delta: "fixture-control " + prefix})
	})
	check("live TUI", f.service.TUISnapshot(query))
	record()
	decision := make(chan runtime.Decision, 1)
	f.do(func(req worker.Request) {
		req.ObserveReply("fixture-control " + prefix + suffix + " p4Z")
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "tool", Delta: suffix + " p4Z Authorization: Bearer v8K", Status: "failed"})
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "thought", Delta: suffix + " p4Z", Done: true})
		req.Approvals.Pending("review", runtime.Operation{ItemID: "tool", Kind: "command", Command: command}, func(d runtime.Decision) error { decision <- d; return nil })
	})
	record()
	status, err := f.service.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	check("pending status", status)
	for _, view := range []Request{f.service.Snapshot().Requests[id], f.service.TUISnapshot(query).Requests[id]} {
		if len(view.Approvals) != 1 || view.Approvals[0].Command != command {
			t.Fatal("the pending local review lost the original command")
		}
	}
	if err := f.service.DecideApproval(status.Approvals[0].ID, DecisionDeny); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-decision:
		if result != runtime.Deny {
			t.Fatal("wrong approval decision")
		}
	default:
		t.Fatal("approval decision did not reach the runtime")
	}
	check("resolved TUI", f.service.Snapshot())
	f.end()
	if _, err := f.service.Wait(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.service.CloseWorker(t.Context(), workerID); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchive(f.service.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	check("archive", archive)
}

func TestDiagnosticSecretsStartupAndRecovery(t *testing.T) {
	root := t.TempDir()
	s := newStartupTestService(t, root, startupTestBackend{err: errors.New("fixture-control Authorization: Bearer p4Z proxy https://proxyFixture:z8W@example.invalid")})
	r, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Test startup"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(t.Context(), r.RequestID); err != nil {
		t.Fatal(err)
	}
	restored := newStartupTestService(t, copyReviewRecords(t, root), startupTestBackend{})
	for _, service := range []*Service{s, restored} {
		status, err := service.Status(r.RequestID)
		if err != nil || status.Status != failed {
			t.Fatal("missing startup failure")
		}
		redacttest.Check(t, "startup failure", status.Error, "fixture-control", "p4Z", "z8W", "proxyFixture")
	}
}

func TestDiagnosticSecretsRecordErrorAndLogSelection(t *testing.T) {
	f := startRecordFixture(t, func(context.Context, string, string) (worker.RuntimeRecord, error) {
		return worker.RuntimeRecord{Kind: worker.RecordExport}, errors.New("fixture-control Authorization: Basic v8K")
	})
	f.backend.outcome <- errors.New("fixture-control Cookie: sid=p4Z")
	r := f.finished()
	redacttest.Check(t, "service log", f.logged.String(), "fixture-control", "v8K")
	f.writeServiceLog("request "+r.RequestID+"XYZ foreign-content", "request "+r.RequestID+" request_other foreign-content",
		"request "+r.RequestID+" fixture-control Authorization: Bearer z8W")
	diagnosis := f.diagnosis()
	if len(diagnosis.LogLines) != 1 {
		t.Fatal("diagnosis did not select the exact request")
	}
	data, err := json.Marshal(diagnosis)
	if err != nil {
		t.Fatal(err)
	}
	redacttest.Check(t, "diagnosis", string(data), "fixture-control", "foreign-content", "p4Z", "v8K", "z8W")
}

func TestDiagnosticSecretsThinkingTail(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	f.do(func(req worker.Request) {
		for _, chunk := range []string{strings.Repeat("x", thinkingTextLimit), "abc", "def"} {
			req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "block", Delta: chunk})
		}
	})
	id := f.receipt.RequestID
	block := f.service.Snapshot().Thinking[id][0]
	if block.CutBytes != 6 || len(block.Text) != thinkingTextLimit || !strings.HasSuffix(block.Text, "abcdef") {
		t.Fatal("a projected line counted the truncated prefix more than once")
	}
	f.service.mu.Lock()
	defer f.service.mu.Unlock()
	for _, line := range f.service.requests[id].output.lines {
		if len(line.raw) > 4096 {
			t.Fatal("unbounded raw thinking line")
		}
	}
}

func TestDiagnosticSecretsOlderRecord(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	f.end()
	id := f.receipt.RequestID
	if _, err := f.service.Wait(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.service.CloseWorker(t.Context(), f.receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	dir := copyReviewRecords(t, f.service.stateDir)
	path := filepath.Join(dir, id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record requestRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Request.Reply = "fixture-control Authorization: Bearer p4Z"
	record.Request.ToolGroups = []ToolGroup{{Kind: "exec", Call: "curl https://proxyFixture:z8W@example.invalid", Output: "Cookie: sid=v8K"}}
	data, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	archive, err := ReadArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	redacttest.Check(t, "older archive", string(out), "fixture-control", "p4Z", "z8W", "proxyFixture", "v8K")
}
