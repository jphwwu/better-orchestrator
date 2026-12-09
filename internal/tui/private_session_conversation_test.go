package tui

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

// A private session belongs to one conversation, so its conversation view
// lists the workers without conversation headers, in section order.
func TestPrivateSessionConversationViewShowsNoConversationHeader(t *testing.T) {
	for _, inbox := range []bool{false, true} {
		m := inboxGroupsModel(150, 40)
		m.sessions[0].info.Shared = false
		m.inboxOpen = inbox

		assertAbsent(t, m, "No conversation", "▾ First", "▾ Second", "▸ First")
		assertOrder(t, m, "unread", "younger-working", "older-ready", "younger-ready")
		if len(m.claudeSubagents()) == 0 {
			t.Fatal("the Claude subagents are gone")
		}
		if m.showsSectionHeaders() {
			t.Fatalf("inbox=%v: the private tab still shows section headers", inbox)
		}
		for _, item := range m.listItems(m.inboxSections(), nil, nil) {
			if item.selection.kind == sectionRow {
				t.Fatalf("inbox=%v: the list holds a header row", inbox)
			}
		}
	}
}

func TestPrivateSessionKeepsHeadersInTheOtherViews(t *testing.T) {
	for _, mode := range []local.WorkerGrouping{local.GroupByRun, local.GroupByState} {
		m := inboxGroupsModel(150, 40)
		m.sessions[0].info.Shared = false
		m.settings = &local.TUISettings{WorkerGrouping: mode}
		if !m.showsSectionHeaders() {
			t.Errorf("%s view of a private tab shows no headers", mode)
		}
	}
}

func TestSharedTabConversationViewShowsConversationHeaders(t *testing.T) {
	for _, inbox := range []bool{false, true} {
		m := inboxGroupsModel(150, 40)
		m.sessions[0].info.Shared = true
		m.inboxOpen = inbox

		assertOrder(t, m, "▾ First", "unread", "younger-working")
	}
}
