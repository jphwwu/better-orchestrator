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

// mixedModel lists a Codex worker with a context window, a Claude Code
// reviewer and an OpenCode worker.
func mixedModel(width int) model {
	m := columnsModel(width)
	percent := 43.0
	m.data.Workers = []core.Worker{
		{ID: "w1", Runtime: core.RuntimeCodex, Role: "writing", Status: "working",
			Worktree:      &core.Worktree{Path: "/wt", Branch: "better-orchestrator/worker_X3UH"},
			ModelSettings: codex.ModelSettings{Model: "gpt-6.2-sol", Effort: "medium"},
			Usage:         &core.WorkerUsage{ContextPercent: &percent}},
		{ID: "w2", Runtime: core.RuntimeClaudeCode, Role: "read-only", Status: "ready",
			ModelSettings: codex.ModelSettings{Model: "claude-opus-4-7", Effort: "high"}},
		{ID: "w3", Runtime: core.RuntimeOpenCode, Role: "writing", Status: "ready",
			ModelSettings: codex.ModelSettings{Model: "openai/gpt-5.1", Effort: "medium"}},
	}
	m.data.Workers[0].Kind, m.data.Workers[0].Name = "implementer", "api"
	m.data.Workers[1].Kind, m.data.Workers[1].Name = "reviewer", "Documentation reviewer"
	m.data.Workers[2].Name = "billing"
	m.changeCounts = map[string]changeCount{"w1": {changed: 1, untracked: 2, known: true}}

	return m
}

func TestWidthsKeepExactlyTheColumnsThatFitAndDropBranchAndContextFirst(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  []string
	}{
		{200, []string{"TIME", "CHANGES", "MODEL", "ROLE", "RUNTIME", "BRANCH", "CONTEXT"}},
		{120, []string{"TIME", "CHANGES", "MODEL", "ROLE", "RUNTIME"}},
		{100, []string{"TIME", "CHANGES", "MODEL", "ROLE", "RUNTIME"}},
		{80, []string{"TIME", "CHANGES", "MODEL", "ROLE"}},
		{50, []string{"TIME"}},
	} {
		m := mixedModel(tc.width)
		if got := optionalTitles(headingOf(t, m)); !slices.Equal(got, tc.want) {
			t.Errorf("width %d: columns %v, want %v", tc.width, got, tc.want)
		}
		fitsTheTerminal(t, m)
	}

	// At 100 columns the state words are whole; MODEL gives its room first and
	// keeps at least its model name.
	m := mixedModel(100)
	for _, want := range []string{"ready, read", "working", "claude-opus-4-7", "openai/gpt-5.1", "sol 6.2 · medium"} {
		find(t, m, want)
	}
}

func TestNoColumnIsSqueezedWhileBranchOrContextCouldLeave(t *testing.T) {
	// From the width where everything but BRANCH fits whole, BRANCH leaves
	// alone; CONTEXT leaves before MODEL, ROLE or RUNTIME lose a letter.
	for width := 60; width <= 200; width++ {
		m := mixedModel(width)
		heading := headingOf(t, m)
		if !hasTitle(heading, "MODEL") {
			continue
		}
		if hasTitle(heading, "BRANCH") && !hasTitle(heading, "CONTEXT") {
			t.Errorf("width %d: BRANCH shows without CONTEXT: %v", width, heading)
		}
		if (hasTitle(heading, "BRANCH") || hasTitle(heading, "CONTEXT")) && strings.Contains(strings.Join(screen(m), "\n"), "…") {
			t.Errorf("width %d: a column is cut while BRANCH or CONTEXT still shows", width)
		}
	}
}

func TestFitColumnsWithoutStayFlagsKeepsTheFirstThreeColumns(t *testing.T) {
	columns := make([]tableColumn, 5)
	for index := range columns {
		columns[index] = tableColumn{title: "COLUMN", least: 6, yields: 1, cells: []string{"cell"}, style: func(_ int, text string) string { return text }}
	}

	fitted := fitColumns(columns, 1)
	if len(fitted) != stableColumns {
		t.Fatalf("%d columns left, want the first %d", len(fitted), stableColumns)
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

func TestSettingsDialogSaysWhyContextIsHiddenAndHintsTheKeysInTheLocalNotation(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	m := columnsModel(150)
	m.loadSettings()
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "[x] CONTEXT · shown once a worker reports it")
	find(t, m, "click, or "+m.keys.altRange("1", "7"))

	percent := 42.0
	m.data.Workers[0].Usage = &core.WorkerUsage{ContextPercent: &percent}
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "shown once") {
		t.Fatalf("the dialog still explains CONTEXT although a worker reports it:\n%s", text)
	}

	if got := notationFor("darwin").altRange("1", "7"); !strings.Contains(got, "⌥1") || !strings.Contains(got, "Meta") {
		t.Errorf("mac hint = %q, want Option notation with the Meta reminder", got)
	}
}

func TestCardShowsModelEffortAndContextLikeTheTable(t *testing.T) {
	m := mixedModel(150)
	if card := workerModelSummary(m.data.Workers[0], 40); card != "sol 6.2 · medium · 43%" {
		t.Fatalf("card = %q, want model, effort and context", card)
	}
}
