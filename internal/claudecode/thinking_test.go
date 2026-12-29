package claudecode

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestClaudeCodeStreamsThinkingAndKeepsRedactedBlocksEmpty(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	var events int
	turn := turnUpdates{observeEvent: func() { events++ }, thinking: thinkingStream{
		turnID: "turn", observe: func(update runtime.ThinkingUpdate) { updates = append(updates, update) },
	}}
	lines := []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"First line"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"\nSecond line"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque signature"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"assistant","message":{"id":"msg","content":[{"type":"thinking","thinking":"First line\nSecond line","signature":"opaque signature"}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque stream data"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":1}}`,
		`{"type":"assistant","message":{"id":"msg","content":[{"type":"redacted_thinking","data":"opaque stream data"}]}}`,
		`{"type":"assistant","message":{"id":"msg","content":[{"type":"redacted_thinking","data":"opaque unstreamed block"}]}}`,
		`{"type":"stream_event","event":{"type":"message_stop"}}`,
		`{"type":"assistant","message":{"id":"fallback","content":[{"type":"thinking","thinking":"Complete summary"},{"type":"redacted_thinking","data":"opaque fallback data"}]}}`,
	}
	for _, line := range lines {
		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		turn.observe(event)
	}

	completed := "First line\nSecond line"
	want := []runtime.ThinkingUpdate{
		{TurnID: "turn", ItemID: "1"},
		{TurnID: "turn", ItemID: "1", Delta: "First line"},
		{TurnID: "turn", ItemID: "1", Delta: "\nSecond line"},
		{TurnID: "turn", ItemID: "1", Done: true},
		{TurnID: "turn", ItemID: "1", Text: &completed, Done: true},
		{TurnID: "turn", ItemID: "2", Done: true, Withheld: true},
		{TurnID: "turn", ItemID: "3", Done: true, Withheld: true},
		{TurnID: "turn", ItemID: "4", Delta: "Complete summary", Done: true},
		{TurnID: "turn", ItemID: "5", Done: true, Withheld: true},
	}
	if !reflect.DeepEqual(updates, want) || events != len(lines) {
		t.Fatalf("thinking updates = %+v, runtime events = %d", updates, events)
	}
}

func TestClaudeCodeFillsEmptyStreamedThinkingFromCompletedAssistantBlocks(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	turn := turnUpdates{thinking: thinkingStream{
		turnID: "turn", observe: func(update runtime.ThinkingUpdate) { updates = append(updates, update) },
	}}
	for _, line := range []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":""}}}`,
		`{"type":"assistant","message":{"id":"msg","content":[{"type":"thinking","thinking":"First completed thought"},{"type":"thinking","thinking":"Second completed thought"}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":1}}`,
	} {
		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		turn.observe(event)
	}

	first, second := "First completed thought", "Second completed thought"
	want := []runtime.ThinkingUpdate{
		{TurnID: "turn", ItemID: "1"},
		{TurnID: "turn", ItemID: "1", Done: true},
		{TurnID: "turn", ItemID: "2"},
		{TurnID: "turn", ItemID: "1", Text: &first, Done: true},
		{TurnID: "turn", ItemID: "2", Text: &second, Done: true},
	}
	if !reflect.DeepEqual(updates, want) {
		t.Fatalf("thinking updates = %+v, want completed text in the original item IDs", updates)
	}
}

func TestClaudeCodePlacesCompletedThinkingBeforeAnAlreadyStreamedTool(t *testing.T) {
	var updates []runtime.ThinkingUpdate
	var tools []runtime.ToolUpdate
	turn := turnUpdates{id: "tool-turn", tool: func(update runtime.ToolUpdate) { tools = append(tools, update) }, thinking: thinkingStream{
		turnID: "thinking-turn", observe: func(update runtime.ThinkingUpdate) { updates = append(updates, update) },
	}}
	for _, line := range []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"read","name":"Read"}}}`,
		`{"type":"assistant","message":{"id":"msg","content":[{"type":"thinking","thinking":"Read the source first."},{"type":"tool_use","id":"read","name":"Read"}]}}`,
	} {
		var event streamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		turn.observe(event)
	}

	want := []runtime.ThinkingUpdate{{
		TurnID: "thinking-turn", ItemID: "1", Delta: "Read the source first.", Done: true,
		Before: &runtime.ThinkingAnchor{TurnID: "tool-turn", ItemID: "read", Tool: true},
	}}
	if len(tools) == 0 || tools[0].ItemID != "read" || !reflect.DeepEqual(updates, want) {
		t.Fatalf("thinking updates = %+v, tools = %+v", updates, tools)
	}
}

func TestClaudeCodePlacesSplitAssistantThinkingBeforeAnAlreadyStreamedTool(t *testing.T) {
	const (
		messageStart = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg"}}}`
		toolStart    = `{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"read","name":"Read"}}}`
		messageStop  = `{"type":"stream_event","event":{"type":"message_stop"}}`
		firstThought = `{"type":"assistant","message":{"id":"msg","content":[{"type":"thinking","thinking":"Before the tool."}]}}`
		toolReplay   = `{"type":"assistant","message":{"id":"msg","content":[{"type":"tool_use","id":"read","name":"Read"}]}}`
		lastThought  = `{"type":"assistant","message":{"id":"msg","content":[{"type":"thinking","thinking":"After the tool."}]}}`
	)
	for _, tt := range []struct {
		name        string
		completions []string
	}{
		{name: "thought before tool replay", completions: []string{firstThought, toolReplay, lastThought}},
		{name: "tool replay before thought", completions: []string{toolReplay, firstThought, lastThought}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var updates []runtime.ThinkingUpdate
			var tools []runtime.ToolUpdate
			turn := turnUpdates{id: "tool-turn", tool: func(update runtime.ToolUpdate) { tools = append(tools, update) }, thinking: thinkingStream{
				turnID: "thinking-turn", observe: func(update runtime.ThinkingUpdate) { updates = append(updates, update) },
			}}
			for _, line := range append([]string{messageStart, toolStart, messageStop}, tt.completions...) {
				var event streamEvent
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				turn.observe(event)
			}

			want := []runtime.ThinkingUpdate{
				{
					TurnID: "thinking-turn", ItemID: "1", Delta: "Before the tool.", Done: true,
					Before: &runtime.ThinkingAnchor{TurnID: "tool-turn", ItemID: "read", Tool: true},
				},
				{TurnID: "thinking-turn", ItemID: "2", Delta: "After the tool.", Done: true},
			}
			if len(tools) == 0 || tools[0].ItemID != "read" || !reflect.DeepEqual(updates, want) {
				t.Fatalf("thinking updates = %+v, tools = %+v", updates, tools)
			}
		})
	}
}

func TestClaudeCodePlacesCompletedThinkingBeforeLaterThinkingOfTheSameType(t *testing.T) {
	const (
		first  = `{"type":"thinking","thinking":"Completed first thought"}`
		second = `{"type":"thinking","thinking":"Completed second thought"}`
	)
	assistant := func(content string) string {
		return `{"type":"assistant","message":{"id":"msg","content":[` + content + `]}}`
	}
	for _, tt := range []struct {
		name        string
		completions []string
	}{
		{name: "full assistant message", completions: []string{assistant(first + "," + second)}},
		{name: "split assistant message", completions: []string{assistant(first), assistant(second)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var updates []runtime.ThinkingUpdate
			turn := turnUpdates{thinking: thinkingStream{
				turnID: "turn", observe: func(update runtime.ThinkingUpdate) { updates = append(updates, update) },
			}}
			partial := []string{
				`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"Streamed second thought"}}}`,
				`{"type":"stream_event","event":{"type":"content_block_stop","index":1}}`,
			}
			for _, line := range append(partial, tt.completions...) {
				var event streamEvent
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				turn.observe(event)
			}

			completed := "Completed second thought"
			want := []runtime.ThinkingUpdate{
				{TurnID: "turn", ItemID: "1", Delta: "Streamed second thought"},
				{TurnID: "turn", ItemID: "1", Done: true},
				{
					TurnID: "turn", ItemID: "2", Delta: "Completed first thought", Done: true,
					Before: &runtime.ThinkingAnchor{TurnID: "turn", ItemID: "1"},
				},
				{TurnID: "turn", ItemID: "1", Text: &completed, Done: true},
			}
			if !reflect.DeepEqual(updates, want) {
				t.Fatalf("thinking updates = %+v, want the first thought anchored before the streamed second thought", updates)
			}
		})
	}
}
