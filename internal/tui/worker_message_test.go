package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWorkerMessageAppearsBetweenStepsAsAMessageNotThinking(t *testing.T) {
	m := testModel(120, 35)
	request := m.data.Requests["r1"]
	request.ToolGroups = []core.ToolGroup{
		{TurnID: "turn", ItemID: "first", Kind: "exec", Call: "read sources", Status: "completed"},
		{TurnID: "turn", ItemID: "second", Kind: "exec", Call: "run checks", Status: "completed"},
	}
	m.data.Requests["r1"] = request

	start := time.Now()
	m.data.Thinking = map[string][]core.ThinkingBlock{"r1": {
		{TurnID: "turn", ItemID: "message-1", Message: true, AfterToolGroups: 1, StartedAt: start, FinishedAt: start,
			Text: "Checking the edge case.\nThen the second part.", CutBytes: 77},
	}}

	find(t, m, "▸ 2 steps")
	m = shortcut(shortcut(m, tea.KeyCtrlN), tea.KeyCtrlO)
	_, first := find(t, m, "▸ exec read sources")
	_, message := find(t, m, "▸ Message · Checking the edge case.")
	_, second := find(t, m, "▸ exec run checks")
	if !(first < message && message < second) {
		t.Fatalf("history lines out of order: %d, %d, %d", first, message, second)
	}
	shown := strings.Join(screen(m), "\n")
	if strings.Contains(shown, "Then the second part.") || strings.Contains(shown, "Thinking") {
		t.Fatalf("folded message shows its second line or reads as thinking:\n%s", shown)
	}
	find(t, m, "▾ 2 steps")

	m = shortcut(shortcut(m, tea.KeyCtrlN), tea.KeyCtrlN)
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ Message")
	find(t, m, "77 earlier bytes cut")
	find(t, m, "Checking the edge case.")
	find(t, m, "Then the second part.")
	m = shortcut(m, tea.KeyCtrlO)
	if strings.Contains(strings.Join(screen(m), "\n"), "Then the second part.") {
		t.Fatal("Ctrl+O left the message expanded")
	}
}
