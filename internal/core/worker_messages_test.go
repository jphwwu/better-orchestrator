package core

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func workerMessage(turn, item, text string) runtime.ThinkingUpdate {
	return runtime.ThinkingUpdate{TurnID: turn, ItemID: item, Message: true, Text: &text, Done: true}
}

func TestWorkerMessagesSitBetweenTheStepsAndAreNotSteps(t *testing.T) {
	f := startSilenceFixture(t, RuntimeOpenCode)
	defer close(f.script)

	f.do(func(req worker.Request) {
		req.ObserveThinking(workerMessage("turn", "message-1", "I'll read first."))
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "first", Kind: "read", Status: completed})
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "thought", Delta: "Reasoning"})
		req.ObserveThinking(workerMessage("turn", "message-2", "Now the tests."))
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "second", Kind: "read", Status: completed})
		req.ObserveThinking(workerMessage("turn", "message-3", "This turned out to be the reply."))
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "message-3", Message: true, Remove: true})
	})

	blocks := f.service.Snapshot().Thinking[f.receipt.RequestID]
	type entry struct {
		item    string
		message bool
		after   int
	}
	var got []entry
	for _, block := range blocks {
		got = append(got, entry{block.ItemID, block.Message, block.AfterToolGroups})
	}
	want := []entry{{"message-1", true, 0}, {"thought", false, 1}, {"message-2", true, 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}

	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	full, compact := status.CoordinatorResult(true), status.CoordinatorResult(false)
	wantMessages := []WorkerMessage{{AfterToolGroups: 0, Text: "I'll read first."}, {AfterToolGroups: 1, Text: "Now the tests."}}
	if !slices.Equal(full.Messages, wantMessages) {
		t.Errorf("messages = %+v, want %+v", full.Messages, wantMessages)
	}
	if len(compact.Messages) != 0 || compact.StepSummary.Steps != 2 || full.StepSummary.Steps != 2 || compact.StepSummary.Failed != 0 {
		t.Errorf("compact messages %+v, steps %d/%d; want no messages and the two tool calls only", compact.Messages, compact.StepSummary.Steps, full.StepSummary.Steps)
	}
	body, err := json.Marshal(compact)
	if err != nil || jsonHasKey(body, "messages") {
		t.Errorf("compact result = %s (%v); want no messages key", body, err)
	}
}

func jsonHasKey(body []byte, key string) bool {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)
	_, found := fields[key]
	return found
}

func TestWorkerMessagesSurviveAServiceRestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := func() {
		cancel()
		service.WaitForShutdown()
	}
	t.Cleanup(stop)

	script := make(chan func(worker.Request))
	service.backends.Register(worker.OpenCode, silenceBackend{script: script})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Review the code."})
	if err != nil {
		t.Fatal(err)
	}
	f := &silenceFixture{t: t, service: service, script: script, receipt: receipt}
	f.do(func(req worker.Request) {
		req.ObserveThinking(workerMessage("turn", "message-1", "I'll read first."))
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "first", Kind: "read", Status: completed})
		req.ObserveThinking(workerMessage("turn", "message-2", "Now the tests."))
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "second", Kind: "read", Status: completed})
	})
	close(script)
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}
	stop()

	restartContext, stopRestart := context.WithCancel(t.Context())
	restarted, err := NewService(restartContext, stateDir, "", "")
	if err != nil {
		stopRestart()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopRestart()
		restarted.WaitForShutdown()
	})

	blocks := restarted.Snapshot().Thinking[receipt.RequestID]
	if len(blocks) != 2 || !blocks[0].Message || blocks[0].Text != "I'll read first." || blocks[0].AfterToolGroups != 0 ||
		!blocks[1].Message || blocks[1].Text != "Now the tests." || blocks[1].AfterToolGroups != 1 {
		t.Fatalf("recovered history = %+v", blocks)
	}
	status, err := restarted.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if messages := status.CoordinatorResult(true).Messages; len(messages) != 2 || messages[1].Text != "Now the tests." {
		t.Fatalf("recovered messages = %+v", messages)
	}
}

// A record written before messages were kept has reasoning blocks only; they
// load as before, and a block says it is a message only when it is one.
func TestRecordWithoutMessagesLoads(t *testing.T) {
	t.Parallel()
	var record requestRecord
	old := `{"request":{"request_id":"request_old"},"thinking":[{"turn_id":"turn","item_id":"thought","after_tool_groups":1,"text":"Reasoning","started_at":"2026-12-01T10:00:00Z"}]}`
	if err := json.Unmarshal([]byte(old), &record); err != nil || len(record.Thinking) != 1 || record.Thinking[0].Message || record.Thinking[0].Text != "Reasoning" {
		t.Fatalf("old record = %+v, %v", record, err)
	}
	request := Request{thinking: []ThinkingBlock{{ItemID: "thought", Text: "Reasoning"}, {ItemID: "message-1", Message: true, Text: "Hello."}}}
	data, err := json.Marshal(recordRequest(request))
	if err != nil {
		t.Fatal(err)
	}
	var again requestRecord
	if err := json.Unmarshal(data, &again); err != nil || len(again.Thinking) != 2 || again.Thinking[0].Message || !again.Thinking[1].Message {
		t.Fatalf("round trip = %+v, %v (%s)", again, err, data)
	}
	if messages := (Request{thinking: again.Thinking}).workerMessages(); len(messages) != 1 || messages[0].Text != "Hello." {
		t.Fatalf("messages = %+v", messages)
	}
}
