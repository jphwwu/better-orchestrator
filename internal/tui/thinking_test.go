package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestThinkingAppearsBetweenStepsAndExpandsWithCtrlO(t *testing.T) {
	m := testModel(120, 35)
	request := m.data.Requests["r1"]
	request.ToolGroups = []core.ToolGroup{
		{TurnID: "turn", ItemID: "first", Kind: "exec", Call: "read sources", Status: "completed"},
		{TurnID: "turn", ItemID: "second", Kind: "exec", Call: "run checks", Status: "completed"},
	}
	m.data.Requests["r1"] = request

	start := time.Now()
	m.data.Thinking = map[string][]core.ThinkingBlock{"r1": {
		{TurnID: "turn", ItemID: "thought", AfterToolGroups: 1, StartedAt: start, FinishedAt: start.Add(12 * time.Second), Text: "Compare inputs.\nCheck the edge case.", CutBytes: 123},
		{TurnID: "turn", ItemID: "hidden", AfterToolGroups: 2, StartedAt: start, FinishedAt: start},
	}}

	find(t, m, "▸ 2 steps")
	m = shortcut(shortcut(m, tea.KeyCtrlN), tea.KeyCtrlO)
	_, first := find(t, m, "▸ exec read sources")
	_, thought := find(t, m, "▸ Thinking · 12s")
	_, second := find(t, m, "▸ exec run checks")
	_, hidden := find(t, m, "▸ Thinking (hidden by the provider)")
	if !(first < thought && thought < second && second < hidden) {
		t.Fatalf("history lines out of order: %d, %d, %d, %d", first, thought, second, hidden)
	}
	if strings.Contains(strings.Join(screen(m), "\n"), "Compare inputs.") {
		t.Fatal("collapsed thinking displayed its text")
	}

	m = shortcut(shortcut(m, tea.KeyCtrlN), tea.KeyCtrlN)
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ Thinking · 12s")
	find(t, m, "123 earlier bytes cut")
	find(t, m, "Compare inputs.")
	find(t, m, "Check the edge case.")
	m = shortcut(m, tea.KeyCtrlO)
	if strings.Contains(strings.Join(screen(m), "\n"), "Check the edge case.") {
		t.Fatal("Ctrl+O left the thinking expanded")
	}
}

func TestLiveThinkingShowsTheLatestLineUntilTheBlockFinishes(t *testing.T) {
	m := testModel(120, 35)
	request := m.data.Requests["r1"]
	request.Status = "working"
	m.data.Requests["r1"] = request
	m.data.Thinking = map[string][]core.ThinkingBlock{"r1": {{ItemID: "thought", Text: "First line", StartedAt: time.Now()}}}
	find(t, m, "▸ Thinking · First line")

	block := &m.data.Thinking["r1"][0]
	block.Text += "\nLive continuation\n"
	find(t, m, "▸ Thinking · Live continuation")
	if strings.Contains(strings.Join(screen(m), "\n"), "First line") {
		t.Fatal("collapsed thinking still showed its previous line")
	}

	block.Text += strings.Repeat("long ", 40) + "Visible tail"
	find(t, m, "Visible tail")

	block.FinishedAt = block.StartedAt.Add(time.Second)
	find(t, m, "▸ Thinking · 1s")
}

func TestEmptyThinkingIsHiddenOnlyAfterTheBlockFinishes(t *testing.T) {
	m := testModel(120, 35)
	request := m.data.Requests["r1"]
	request.Status = "working"
	m.data.Requests["r1"] = request
	m.data.Thinking = map[string][]core.ThinkingBlock{"r1": {{ItemID: "thought", StartedAt: time.Now()}}}

	_, row := find(t, m, "▸ Thinking")
	if line := screen(m)[row]; strings.Contains(line, "hidden by the provider") {
		t.Fatalf("empty live thinking line = %q", line)
	}

	block := &m.data.Thinking["r1"][0]
	block.FinishedAt = block.StartedAt.Add(time.Second)
	find(t, m, "▸ Thinking (hidden by the provider)")
}
