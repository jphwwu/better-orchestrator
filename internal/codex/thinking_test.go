package codex

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestCodexReasoningPrefersSummaryDeltasAndUsesTheCompletedSnapshot(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	turn := turnResult{threadID: "thread", turnID: "turn", thinking: func(update runtime.ThinkingUpdate) {
		updates = append(updates, update)
	}}
	for _, event := range []struct{ method, params string }{
		{"item/started", `"item":{"type":"userMessage","content":[{"type":"text","text":"Task"}]}`},
		{"item/started", `"item":{"id":"thought","type":"reasoning","summary":[],"content":[]}`},
		{"item/reasoning/textDelta", `"itemId":"thought","delta":"Raw text","contentIndex":0`},
		{"item/reasoning/summaryTextDelta", `"itemId":"thought","delta":"First","summaryIndex":0`},
		{"item/reasoning/textDelta", `"itemId":"thought","delta":"More raw text","contentIndex":0`},
		{"item/reasoning/summaryPartAdded", `"itemId":"thought","summaryIndex":1`},
		{"item/reasoning/summaryTextDelta", `"itemId":"thought","delta":"Second","summaryIndex":1`},
		{"item/completed", `"item":{"id":"thought","type":"reasoning","summary":["First","Second (final)"],"content":["Raw text"]}`},
		{"item/completed", `"item":{"id":"hidden","type":"reasoning","summary":[],"content":[]}`},
	} {
		params := json.RawMessage(`{"threadId":"thread","turnId":"turn",` + event.params + `}`)
		if err := turn.observe(message{Method: event.method, Params: params}, func(ToolUpdate) {}, func(string) {}); err != nil {
			t.Fatal(err)
		}
	}

	empty, final := "", "First\n\nSecond (final)"
	want := []runtime.ThinkingUpdate{
		{TurnID: "turn", ItemID: "thought"},
		{TurnID: "turn", ItemID: "thought", Delta: "Raw text"},
		{TurnID: "turn", ItemID: "thought", Text: &empty, Delta: "First", Summary: true},
		{TurnID: "turn", ItemID: "thought"},
		{TurnID: "turn", ItemID: "thought", Delta: "\n\nSecond", Summary: true},
		{TurnID: "turn", ItemID: "thought", Text: &final, Done: true, Summary: true},
		{TurnID: "turn", ItemID: "hidden", Done: true},
	}
	if !reflect.DeepEqual(updates, want) {
		t.Fatalf("thinking updates = %+v, want %+v", updates, want)
	}
}
