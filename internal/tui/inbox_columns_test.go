package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func columnsModel(width int) model {
	m := testModel(width, 24)
	m.inboxOpen = true
	return m
}

// headingOf is the table's column titles.
func headingOf(t *testing.T, m model) []string {
	t.Helper()
	_, y := find(t, m, "NAME")
	return strings.Fields(screen(m)[y])
}

// optionalTitles are the optional columns of a heading, in the order shown.
func optionalTitles(heading []string) []string {
	var titles []string
	for _, word := range heading {
		if word != "NAME" && word != "STATE" {
			titles = append(titles, word)
		}
	}

	return titles
}

func hasTitle(heading []string, title string) bool {
	return slices.Contains(heading, title)
}

func TestRuntimeColumnShowsTheEngineAndRoleCarriesTheKind(t *testing.T) {
	m := columnsModel(150)
	m.data.Workers[0].Runtime = core.RuntimeClaudeCode
	m.data.Workers[0].Kind = "reviewer"
	m.data.Workers[0].Role = "read-only"
	m.data.Workers[1].Runtime = core.RuntimeOpenCode
	m.data.Workers[1].Kind = "implementer"
	m.data.Workers[1].Role = ""

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{core.RuntimeClaudeCode.Label(), core.RuntimeOpenCode.Label(), "reviewer · read-only"} {
		if !strings.Contains(text, want) {
			t.Errorf("the table lacks %q:\n%s", want, text)
		}
	}
	// A worker without a role shows its kind alone.
	if got := workerRoleCell(m.data.Workers[1]); got != "implementer" {
		t.Errorf("role cell without a role = %q, want the kind alone", got)
	}
	if got := workerRoleCell(core.Worker{Role: "writing"}); got != "writing" {
		t.Errorf("role cell without a kind = %q, want the role alone", got)
	}
}

func TestModelColumnShowsTheEffortForEveryRuntime(t *testing.T) {
	for _, runtime := range []core.Runtime{core.RuntimeCodex, core.RuntimeOpenCode, core.RuntimeClaudeCode} {
		worker := core.Worker{Runtime: runtime, ModelSettings: codex.ModelSettings{Model: "some-model", Effort: "high"}}
		if got := shortModelSettings(worker); got != "some-model · high" {
			t.Errorf("%s: model cell = %q, want model · effort", runtime.Label(), got)
		}
	}

	// Without an effort the model stands alone for runtimes that may not have one.
	worker := core.Worker{Runtime: core.RuntimeClaudeCode, ModelSettings: codex.ModelSettings{Model: "opus"}}
	if got := shortModelSettings(worker); got != "opus" {
		t.Errorf("model cell without an effort = %q, want the model alone", got)
	}
}

func TestTimeColumnKeepsTheLastRequestDurationAfterTheWorkerFinishes(t *testing.T) {
	m := columnsModel(150)
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	request := m.data.Requests["r3"]
	request.StartedAt, request.FinishedAt = start, start.Add(2*time.Minute+5*time.Second)
	m.data.Requests["r3"] = request

	if got := m.lastRequestDuration(m.data.Workers[1]); got != "2:05" {
		t.Fatalf("last request duration = %q, want 2:05", got)
	}
	find(t, m, "2:05")

	// A worker that never ran a timed request still shows a dash.
	if got := m.lastRequestDuration(m.data.Workers[0]); got != "" {
		t.Fatalf("duration without a finished request = %q, want none", got)
	}
}

func TestDefaultColumnOrderAndNarrowWidthsDropBranchAndContextFirst(t *testing.T) {
	order := []string{"TIME", "CHANGES", "MODEL", "ROLE", "RUNTIME", "BRANCH", "CONTEXT"}
	previous := len(order) + 1
	for _, width := range []int{200, 110, 90, 75, 50} {
		m := columnsModel(width)
		m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "better-orchestrator/worker_X3UH"}
		percent := 42.0
		m.data.Workers[0].Usage = &core.WorkerUsage{ContextPercent: &percent}

		titles := optionalTitles(headingOf(t, m))
		if !slices.Equal(titles, order[:len(titles)]) {
			t.Errorf("width %d: columns %v are not the start of the default order %v", width, titles, order)
		}
		if len(titles) > previous || len(titles) == 0 {
			t.Errorf("width %d: %d columns after %d at a wider terminal", width, len(titles), previous)
		}
		previous = len(titles)
		if width == 200 && len(titles) != len(order) {
			t.Errorf("the widest table shows %v, want every column", titles)
		}
		if width == 50 && !slices.Equal(titles, []string{"TIME"}) {
			t.Errorf("the narrowest table shows %v, want TIME only", titles)
		}
	}

	// Somewhere between, BRANCH and CONTEXT are gone while ROLE stays.
	found := false
	for width := 60; width <= 150; width++ {
		m := columnsModel(width)
		m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "better-orchestrator/worker_X3UH"}
		percent := 42.0
		m.data.Workers[0].Usage = &core.WorkerUsage{ContextPercent: &percent}
		heading := headingOf(t, m)
		found = found || (hasTitle(heading, "ROLE") && !hasTitle(heading, "BRANCH") && !hasTitle(heading, "CONTEXT"))
	}
	if !found {
		t.Error("no width drops BRANCH and CONTEXT while keeping ROLE")
	}
}

func TestContextColumnShowsOnlyWhileAListedWorkerReportsAWindow(t *testing.T) {
	m := columnsModel(150)
	if heading := headingOf(t, m); hasTitle(heading, "CONTEXT") {
		t.Fatalf("CONTEXT shows while no worker reports a window: %q", heading)
	}

	percent := 42.0
	m.data.Workers[1].Usage = &core.WorkerUsage{ContextPercent: &percent}
	if heading := headingOf(t, m); !hasTitle(heading, "CONTEXT") {
		t.Fatalf("CONTEXT is missing while a worker reports a window: %q", heading)
	}
	find(t, m, "42%")
}

func TestHiddenColumnsNeverShowWhateverTheWidth(t *testing.T) {
	for _, width := range []int{50, 80, 120, 200} {
		m := columnsModel(width)
		m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "better-orchestrator/worker_X3UH"}
		percent := 42.0
		m.data.Workers[0].Usage = &core.WorkerUsage{ContextPercent: &percent}
		m.settings = &local.TUISettings{
			ContextWarningThreshold: local.DefaultContextWarningThreshold,
			HiddenWorkerColumns:     "time,model,branch,context",
		}

		heading := headingOf(t, m)
		for _, hidden := range []string{"TIME", "MODEL", "BRANCH", "CONTEXT"} {
			if hasTitle(heading, hidden) {
				t.Errorf("width %d: hidden column %s shows in %q", width, hidden, heading)
			}
		}
		for _, always := range []string{"NAME", "STATE"} {
			if !hasTitle(heading, always) {
				t.Errorf("width %d: %s is missing in %q", width, always, heading)
			}
		}
	}
}

func TestSettingsDialogTurnsColumnsOnAndOffAndKeepsTheChoice(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	open := func() model {
		m := columnsModel(150)
		m.loadSettings()
		return m
	}
	shown := func(t *testing.T, m model, titles ...string) {
		t.Helper()
		heading := headingOf(t, m)
		for _, title := range titles {
			if !hasTitle(heading, title) {
				t.Fatalf("%s is missing in %v", title, heading)
			}
		}
	}
	gone := func(t *testing.T, m model, titles ...string) {
		t.Helper()
		heading := headingOf(t, m)
		for _, title := range titles {
			if hasTitle(heading, title) {
				t.Fatalf("%s still shows in %v", title, heading)
			}
		}
	}

	m := open()
	shown(t, m, "ROLE", "RUNTIME")

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "[x] ROLE")
	find(t, m, "[x] RUNTIME")

	// Alt+4 turns ROLE off; a click turns RUNTIME off.
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}, Alt: true})
	find(t, m, "[ ] ROLE")
	x, y := find(t, m, "[x] RUNTIME")
	m = click(m, x, y)
	find(t, m, "[ ] RUNTIME")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
	gone(t, m, "ROLE", "RUNTIME")

	// A new TUI reads the same choice from the settings file.
	restarted := open()
	gone(t, restarted, "ROLE", "RUNTIME")
	shown(t, restarted, "MODEL")
	restarted = applySettingsInput(restarted, tea.KeyMsg{Type: tea.KeyF9})
	find(t, restarted, "[ ] ROLE")
	find(t, restarted, "[x] MODEL")

	// Turning ROLE on again brings it back.
	restarted = applySettingsInput(restarted, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}, Alt: true})
	restarted = applySettingsInput(restarted, tea.KeyMsg{Type: tea.KeyEnter})
	shown(t, restarted, "ROLE")
	gone(t, restarted, "RUNTIME")
}
