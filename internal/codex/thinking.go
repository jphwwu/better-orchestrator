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

// completedMessage is a message of the worker that is complete.
type completedMessage struct{ itemID, text string }

// recordMessage puts the completed message to the request's history when an
// item other than it starts or completes: the message is then followed by
// something, so it is not the reply. A message without text is not kept.
func (t *turnResult) recordMessage(nextItemID string) {
	message := t.completedMessage
	if message.itemID == "" || message.itemID == nextItemID {
		return
	}
	t.completedMessage = completedMessage{}
	if t.thinking == nil || strings.TrimSpace(message.text) == "" {
		return
	}
	if t.recordedMessages == nil {
		t.recordedMessages = make(map[string]bool)
	}
	t.recordedMessages[message.itemID] = true
	t.thinking(runtime.ThinkingUpdate{TurnID: t.turnID, ItemID: message.itemID, Message: true, Text: &message.text, Done: true})
}

// removeReplyFromHistory drops the message that is the reply from the
// history when the turn ends: an item that started after the last message,
// such as reasoning, a steering message or a compaction, recorded it as one
// followed by something.
func (t *turnResult) removeReplyFromHistory() {
	if t.thinking == nil || !t.recordedMessages[t.replyMessageID] {
		return
	}
	delete(t.recordedMessages, t.replyMessageID)
	t.thinking(runtime.ThinkingUpdate{TurnID: t.turnID, ItemID: t.replyMessageID, Message: true, Remove: true})
}

func (t *turnResult) observeReasoningItem(item toolItem, done bool) {
	if t.thinking == nil || item.ID == "" {
		return
	}

	update := runtime.ThinkingUpdate{TurnID: t.turnID, ItemID: item.ID, Done: done}
	if summary := reasoningText(item.ReasoningSummary); strings.TrimSpace(summary) != "" {
		update.Text = &summary
		update.Summary = true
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

	update := runtime.ThinkingUpdate{TurnID: t.turnID, ItemID: params.ItemID, Delta: params.Delta, Summary: summary}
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
