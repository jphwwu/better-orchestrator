package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestThinkingKeepsItsUTF8TailAndCountsCutBytes(t *testing.T) {
	t.Parallel()
	first := strings.Repeat("ö", thinkingTextLimit/2)
	var block ThinkingBlock
	block.appendText(first)
	block.appendText("abc")
	block.appendText("done")

	want := first[8:] + "abcdone"
	if block.Text != want || block.CutBytes != 8 || len(block.Text) > thinkingTextLimit || !utf8.ValidString(block.Text) {
		t.Fatalf("thinking retained %d bytes and cut %d bytes", len(block.Text), block.CutBytes)
	}
}

func TestThinkingThatArrivesLateUsesItsOriginalPositionInHistory(t *testing.T) {
	f := startSilenceFixture(t, RuntimeClaudeCode)
	defer close(f.script)

	f.do(func(req worker.Request) {
		req.ObserveTool(runtime.ToolUpdate{TurnID: "tools", ItemID: "first", Kind: "read"})
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "thinking", ItemID: "streamed", Delta: "Streamed thought"})
		req.ObserveTool(runtime.ToolUpdate{TurnID: "tools", ItemID: "second", Kind: "read"})
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "thinking", ItemID: "later", Delta: "After the second tool"})
		req.ObserveThinking(runtime.ThinkingUpdate{
			TurnID: "thinking", ItemID: "before-streamed", Delta: "Before the streamed thought", Done: true,
			Before: &runtime.ThinkingAnchor{TurnID: "thinking", ItemID: "streamed"},
		})
		req.ObserveThinking(runtime.ThinkingUpdate{
			TurnID: "thinking", ItemID: "before-tool", Delta: "Before the second tool", Done: true,
			Before: &runtime.ThinkingAnchor{TurnID: "tools", ItemID: "second", Tool: true},
		})
	})

	blocks := f.service.Snapshot().Thinking[f.receipt.RequestID]
	want := []struct {
		id         string
		afterTools int
	}{{"before-streamed", 1}, {"streamed", 1}, {"before-tool", 1}, {"later", 2}}
	if len(blocks) != len(want) {
		t.Fatalf("thinking blocks = %+v, want %d", blocks, len(want))
	}
	for i, expected := range want {
		if block := blocks[i]; block.ItemID != expected.id || block.AfterToolGroups != expected.afterTools {
			t.Fatalf("thinking blocks = %+v, want %+v", blocks, want)
		}
	}
}

func TestThinkingPersistsInTheTUISnapshotAcrossServiceRestart(t *testing.T) {
	t.Parallel()
	const privateText = "Reasoning shown only in the terminal"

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
	service.backends.Register(worker.Codex, silenceBackend{script: script})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeCodex, Task: "Review the code."})
	if err != nil {
		t.Fatal(err)
	}
	f := &silenceFixture{t: t, service: service, script: script, receipt: receipt}
	f.do(func(req worker.Request) {
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "first", Kind: "read", Status: completed})
		req.ObserveThinking(runtime.ThinkingUpdate{TurnID: "turn", ItemID: "thought", Delta: privateText})
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "second", Kind: "read", Status: completed})
	})
	active := service.Snapshot().Thinking[receipt.RequestID]
	if len(active) != 1 || active[0].AfterToolGroups != 1 || !active[0].FinishedAt.IsZero() {
		t.Fatalf("active blocks = %+v", active)
	}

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

	snapshot := restarted.Snapshot()
	blocks := snapshot.Thinking[receipt.RequestID]
	if len(blocks) != 1 || blocks[0].Text != privateText || blocks[0].AfterToolGroups != 1 || blocks[0].FinishedAt.IsZero() {
		t.Fatalf("recovered blocks = %+v", blocks)
	}
	if !active[0].FinishedAt.IsZero() {
		t.Fatal("finishing the request changed an earlier snapshot")
	}

	status, err := restarted.DeliveryStatus(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := restarted.WaitForDelivery(t.Context(), receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range []any{status, result} {
		body, err := json.Marshal(response)
		if err != nil || strings.Contains(string(body), privateText) || strings.Contains(string(body), `"thinking"`) {
			t.Fatalf("coordinator response = %s (%v)", body, err)
		}
	}
}
