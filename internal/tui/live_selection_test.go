package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestWorkerSelectionRefreshesImmediatelyWithOnlyOneRequestInFlight(t *testing.T) {
	m := flatTestModel(160, 24)
	m.ctx = t.Context()
	m.client = local.UserClientFor(local.SessionInfo{StateDir: t.TempDir()})
	m.liveView = &local.SnapshotView{Data: m.data}

	next, tick := m.Update(snapshotMessage{sessionID: m.current, client: m.client, unchanged: true})
	m = next.(model)
	next, first := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = next.(model)
	if m.selected != 1 || first == nil {
		t.Fatal("selecting a different worker did not start an immediate refresh")
	}

	next, extra := m.Update(tick())
	m = next.(model)
	if extra != nil {
		t.Fatal("the previous poll timer started a second refresh")
	}
	next, extra = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = next.(model)
	if m.selected != 0 || extra != nil {
		t.Fatal("another selection started a second request before the first finished")
	}
	_, latest := m.Update(first())
	if latest == nil {
		t.Fatal("the latest selection was not refreshed when the prior command returned")
	}
	if _, ok := latest().(snapshotMessage); !ok {
		t.Fatal("the latest selection waited on another poll timer")
	}
}

func TestConversationActionsReportLoadingUntilDetailsArrive(t *testing.T) {
	for name, msg := range map[string]tea.KeyMsg{
		"copy reply":      {Type: tea.KeyCtrlW},
		"dismiss finding": {Type: tea.KeyRunes, Runes: []rune("d"), Alt: true},
		"fold":            {Type: tea.KeyCtrlG},
	} {
		t.Run(name, func(t *testing.T) {
			m := testModel(160, 24)
			m.liveView = &local.SnapshotView{Data: m.data}

			next, _ := m.Update(msg)
			if got := next.(model).attentionNotice; got != "Loading conversation…" {
				t.Fatalf("notice = %q, want the loading notice", got)
			}
		})
	}
}
