package codex

import (
	"encoding/json"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type reasoningStream struct {
	summary bool
	index   int
}

func (t *turnResult) observeReasoningItem(item toolItem, done bool) {
	if t.thinking == nil || item.ID == "" {
		return
	}

	update := runtime.ThinkingUpdate{TurnID: t.turnID, ItemID: item.ID, Done: done}
	if summary := reasoningText(item.ReasoningSummary); strings.TrimSpace(summary) != "" {
		update.Text = &summary
		if !done {
			t.setReasoningStream(item.ID, reasoningStream{summary: true})
		}
	} else if !t.reasoning[item.ID].summary {
		if content := reasoningText(item.ReasoningContent); strings.TrimSpace(content) != "" {
			update.Text = &content
			if !done {
				t.setReasoningStream(item.ID, reasoningStream{})
			}
		}
	}

	t.thinking(update)
	if done {
		delete(t.reasoning, item.ID)
	}
}

func (t *turnResult) observeReasoningDelta(method string, params turnNotification) {
	if t.thinking == nil || params.ItemID == "" {
		return
	}

	summary := method == "item/reasoning/summaryTextDelta"
	previous, found := t.reasoning[params.ItemID]
	if previous.summary && !summary {
		return
	}

	index := params.ContentIndex
	if summary {
		index = params.SummaryIndex
	}

	update := runtime.ThinkingUpdate{TurnID: t.turnID, ItemID: params.ItemID, Delta: params.Delta}
	switch {
	case found && summary != previous.summary:
		empty := ""
		update.Text = &empty
	case found && index > previous.index:
		update.Delta = "\n\n" + update.Delta
	}

	t.setReasoningStream(params.ItemID, reasoningStream{summary: summary, index: index})
	t.thinking(update)
}

func (t *turnResult) setReasoningStream(itemID string, stream reasoningStream) {
	if t.reasoning == nil {
		t.reasoning = make(map[string]reasoningStream)
	}
	t.reasoning[itemID] = stream
}

func reasoningText(data json.RawMessage) string {
	var parts []string
	if json.Unmarshal(data, &parts) != nil {
		return ""
	}
	return strings.Join(parts, "\n\n")
}
