package tui

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

func testModel(width, height int) model {
	exit := 0
	m := model{
		ctx: context.Background(), width: width, height: height, discovered: true,
		drafts: make(map[string]draft), cancellations: make(map[string]cancellation),
		focusedGroups: make(map[string]toolGroupKey), expandedGroups: make(map[toolGroupKey]bool),
		sessions: []sessionTab{
			{info: local.SessionInfo{ID: "a", Label: "better-orchestrator"}, working: 1},
			{info: local.SessionInfo{ID: "b", Label: "website"}, approvals: 2},
		},
		current: "a",
	}
	m.data = core.Snapshot{
		Workers: []core.Worker{
			{ID: "w1", Repository: "/src/api", Role: "writing", Status: "working", LatestActivity: "Running go test",
				ModelSettings: codex.ModelSettings{Model: "gpt-6.2-sol", Effort: "medium"}, RequestIDs: []string{"r1", "r2"}},
			{ID: "w2", Repository: "/src/docs", Role: "read-only", Status: "ready", RequestIDs: []string{"r3"}},
		},
		Requests: map[string]core.Request{
			"r1": {Receipt: core.Receipt{WorkerID: "w1", RequestID: "r1"}, Task: "Implement the feature.", Sender: core.Coordinator, Status: "completed",
				Reply: "Done.", ToolGroups: []core.ToolGroup{{TurnID: "t", ItemID: "i", Kind: "exec", Call: "go test ./...", Output: "ok\n", Status: "completed", ExitCode: &exit}}},
			"r2": {Receipt: core.Receipt{WorkerID: "w1", RequestID: "r2"}, Task: "Which files changed?", Sender: core.User, Status: "queued"},
			"r3": {Receipt: core.Receipt{WorkerID: "w2", RequestID: "r3"}, Task: "Summarize.", Sender: core.Coordinator, Status: "completed", Reply: "Summary."},
		},
	}
	return m
}

func flatTestModel(width, height int) model {
	m := testModel(width, height)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupFlat, ContextWarningThreshold: local.DefaultContextWarningThreshold}
	return m
}

func screen(m model) []string {
	return strings.Split(ansi.Strip(m.View()), "\n")
}

func TestViewFillsTheTerminalExactly(t *testing.T) {
	for _, size := range [][2]int{{120, 30}, {80, 24}, {50, 20}, {30, 8}} {
		m := testModel(size[0], size[1])
		lines := strings.Split(m.View(), "\n")
		if len(lines) != size[1] {
			t.Errorf("%dx%d: got %d lines", size[0], size[1], len(lines))
		}
		for index, line := range lines {
			if width := lipgloss.Width(line); width > size[0] {
				t.Errorf("%dx%d: line %d is %d cells wide: %q", size[0], size[1], index, width, ansi.Strip(line))
			}
		}
	}
	if os.Getenv("SHOW_SCREEN") != "" {
		for _, size := range [][2]int{{120, 30}, {60, 24}} {
			t.Log("\n" + strings.Join(screen(testModel(size[0], size[1])), "\n"))
		}
	}
}

func TestViewShowsSessionsWorkersAndConversation(t *testing.T) {
	m := testModel(120, 30)
	m.sessions[0].info.Shared = true
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{
		"Better Orchestrator", "better-orchestrator ●1", "website ◉2",
		"● api working", "◐ docs ready, unread", "api · writing · sol 6.2 medium",
		"Coordinating agent · completed", "User · queued", "▸ 1 step · tests ✓", "Worker reply",
		"F3 attention", "all keys",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("screen lacks %q:\n%s", want, text)
		}
	}
}

func TestWorkerCardsShowIdentityAndActivityAcrossWidths(t *testing.T) {
	for _, width := range []int{120, 80, 50} {
		m := flatTestModel(width, 24)
		worker := &m.data.Workers[1]
		worker.Name, worker.Kind = "Scout", "researcher"
		worker.Status, worker.LatestActivity = "awaiting approval", "Indexing source"

		text := strings.Join(screen(m), "\n")
		for _, want := range []string{"◉ Scout", "researcher", "awaiting approval", "Indexing source"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d columns: worker list lacks %q:\n%s", width, want, text)
			}
		}
		if !glyphLeadsState(text, "◉ Scout", "awaiting approval") {
			t.Errorf("%d columns: the needs-you glyph ◉ does not lead the awaiting approval card:\n%s", width, text)
		}
		if bordered := strings.Contains(text, "╭─ ◉ Scout"); bordered != (width != 50) {
			t.Errorf("%d columns: worker card border = %v, want %v", width, bordered, width != 50)
		}
		if !strings.Contains(text, "▌ ● api") {
			t.Errorf("%d columns: selected worker lacks an uncolored marker", width)
		}
	}
}

func TestNarrowWorkerCardKeepsModelWithoutUsage(t *testing.T) {
	m := flatTestModel(50, 24)
	m.data.Workers[0].LatestActivity = strings.Repeat("Running a long command ", 5)
	find(t, m, "sol 6.2 · medium")
}

func TestWorkerCardShowsWritingWorkersApprovalChoiceAcrossWidths(t *testing.T) {
	for _, runtime := range []core.Runtime{core.RuntimeCodex, core.RuntimeOpenCode, core.RuntimeClaudeCode} {
		t.Run(runtime.Label(), func(t *testing.T) {
			for _, width := range []int{120, 80, 50} {
				m := flatTestModel(width, 24)
				m.data.Workers[0].Runtime = runtime
				find(t, m, runtime.Label())
				find(t, m, "No approval")

				m.data.Workers[0].AskApprovals = true
				find(t, m, "Ask first")
			}
		})
	}
}

func TestTallWorkerCardKeepsRuntimeAndAttentionWithALongName(t *testing.T) {
	for _, width := range []int{80, 120} {
		m := flatTestModel(width, 24)
		worker := &m.data.Workers[0]
		worker.Name = "Worker with a very long display name"
		worker.Kind, worker.LatestActivity = "reviewer", "Reading changes"
		worker.Status, worker.Runtime, worker.EffectiveModel = "awaiting approval", core.RuntimeClaudeCode, "sonnet"

		geometry := m.geometry()
		card := m.workerList(geometry.workers.w-4, geometry)[:workerCardRows]
		title := ansi.Strip(card[0])
		if !strings.Contains(title, "▌ ◉ Worker") || !strings.Contains(title, "… •") {
			t.Errorf("%d columns: name or attention marker disappeared: %q", width, title)
		}
		if !glyphLeadsState(ansi.Strip(strings.Join(card, "\n")), "◉ Worker", "awaiting approval") {
			t.Errorf("%d columns: the needs-you glyph ◉ does not lead the awaiting approval card: %q", width, title)
		}
		text := ansi.Strip(strings.Join(card[1:], "\n"))
		for _, want := range []string{"awaiting approval", "[reviewer]", "Reading changes", "Claude Code · sonn"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d columns: card lacks %q:\n%s", width, want, text)
			}
		}
	}
}

// glyphLeadsState reports whether the card that starts with lead (glyph and
// name) shows state on the same row or on the row below, as a card does.
func glyphLeadsState(text, lead, state string) bool {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if !strings.Contains(line, lead) {
			continue
		}
		if strings.Contains(line, state) || index+1 < len(lines) && strings.Contains(lines[index+1], state) {
			return true
		}
	}

	return false
}

func click(m model, x, y int) model {
	next, _ := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	return next.(model)
}

func find(t *testing.T, m model, text string) (int, int) {
	t.Helper()
	for y, line := range screen(m) {
		if x := strings.Index(line, text); x >= 0 {
			return lipgloss.Width(line[:x]), y
		}
	}
	t.Fatalf("screen lacks %q", text)
	return 0, 0
}

func TestMouseSelectsWorkersTogglesGroupsAndSwitchesSessions(t *testing.T) {
	m := testModel(120, 30)

	// The finished request shows one summary line; its group appears after a click on it.
	x, y := find(t, m, "▸ 1 step")
	m = click(m, x, y)
	x, y = find(t, m, "▸ exec go test")
	m = click(m, x, y)
	if !m.expandedGroups[toolGroupKey{workerID: "w1", requestID: "r1", turnID: "t", itemID: "i"}] {
		t.Fatal("click did not expand the tool group")
	}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "Result completed (exit 0)") {
		t.Fatalf("expanded group lacks its result:\n%s", text)
	}

	x, y = find(t, m, "docs")
	m = click(m, x, y)
	if m.selected != 1 {
		t.Fatalf("click selected worker %d, want 1", m.selected)
	}

	x, y = find(t, m, "website")
	m = click(m, x, y)
	if m.current != "b" || len(m.data.Workers) != 0 {
		t.Fatalf("click on tab left session %q with %d workers", m.current, len(m.data.Workers))
	}
}

func TestMouseSelectsWorkerFromCardBorderAndScrollsTheList(t *testing.T) {
	m := flatTestModel(80, 24)
	x, top := find(t, m, "╭─ ◐ docs")
	bottom := top
	for y, line := range screen(m)[top+1:] {
		if strings.HasPrefix(line, "│ ╰") {
			bottom = top + 1 + y
			break
		}
	}
	if bottom == top {
		t.Fatal("worker card lacks a bottom border")
	}

	m = click(m, x, bottom)
	find(t, m, "▌ ◐ docs")

	next, _ := m.Update(tea.MouseMsg{X: x, Y: bottom, Button: tea.MouseButtonWheelUp})
	find(t, next.(model), "▌ ● api")
}

func TestWorkerCardShowsRenamedWorkerAfterRefresh(t *testing.T) {
	m := flatTestModel(80, 24)
	find(t, m, "╭─ ◐ docs")

	snapshot := m.data
	snapshot.Workers = slices.Clone(snapshot.Workers)
	snapshot.Workers[1].Name = "Docs audit"
	next, _ := m.Update(snapshotMessage{sessionID: m.current, data: snapshot})

	find(t, next.(model), "╭─ ◐ Docs audit")
	find(t, next.(model), "▌ ● api")
}

func TestLostSessionConnectionShowsRetryAndRecoversOnTheNextSnapshot(t *testing.T) {
	m := testModel(160, 24)
	snapshot := m.data
	lost := errors.New(`Get "http://better-orchestrator/snapshot": dial unix /tmp/state/tui.sock: connect: connection refused`)

	next, _ := m.Update(snapshotMessage{sessionID: m.current, err: lost})
	find(t, next.(model), "Lost the connection to this session; retrying")
	find(t, next.(model), "connection refused")

	snapshot.Workers = slices.Clone(snapshot.Workers)
	snapshot.Workers[0].LatestActivity = "Reconnecting to the model provider (2/5)"
	next, _ = next.(model).Update(snapshotMessage{sessionID: m.current, data: snapshot})
	find(t, next.(model), "Reconnecting to the model provider (2/5)")
	if text := strings.Join(screen(next.(model)), "\n"); strings.Contains(text, "Lost the connection") {
		t.Fatalf("the notice stayed after the session answered again:\n%s", text)
	}
}

func TestWorkerCardAndHistoryShowAModelProviderThatStaysSilent(t *testing.T) {
	m := flatTestModel(160, 24)
	snapshot := m.data
	snapshot.Workers = slices.Clone(snapshot.Workers)
	snapshot.Workers[0].Status = "working"
	snapshot.Workers[0].LatestActivity = "No answer from the model provider for 3 min"

	next, _ := m.Update(snapshotMessage{sessionID: m.current, data: snapshot})

	// The conversation header has room for the whole text; the narrow worker
	// card cuts it, as it cuts every long activity.
	find(t, next.(model), "● working · No answer from the model provider for 3 min")
	find(t, next.(model), "│ No answer from the model prov")
}

func TestWebFetchApprovalReviewShowsTargetAndScope(t *testing.T) {
	m := testModel(120, 30)
	m.data = core.Snapshot{Workers: []core.Worker{{ID: "w", Repository: "/r", Status: "awaiting approval", RequestIDs: []string{"r"}}},
		Requests: map[string]core.Request{"r": {Approvals: []core.Approval{{ID: "approval_1", State: "pending", Sequence: 1,
			Operation: codex.Operation{Kind: "web fetch", Command: "https://example.test/document",
				Purpose: "Read the fixture document", Rights: "Fetch this URL once and return its contents"}}}}}}
	next, _ := m.trigger("review")
	m = next.(model)
	if m.review == nil {
		t.Fatal("the review did not open for the web fetch approval")
	}

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"web fetch", "https://example.test/document", "Fetch this URL once", "Read the fixture document"} {
		if !strings.Contains(text, want) {
			t.Fatalf("web fetch review is missing %q:\n%s", want, text)
		}
	}
}

func TestMouseOpensApprovalAndKeepsAllowBehindTheFullReview(t *testing.T) {
	m := testModel(120, 30)
	m.data.Workers[0].Status = "awaiting approval"
	request := m.data.Requests["r2"]
	request.Approvals = []core.Approval{{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "rm -rf build", Purpose: "Clean build", Rights: "write"}}}
	m.data.Requests["r2"] = request

	x, y := find(t, m, "F4 review approval_1")
	m = click(m, x, y)
	if m.review == nil || m.review.approval.ID != "approval_1" {
		t.Fatal("click on the approval banner did not open the review")
	}
	x, y = find(t, m, "Allow once")
	m = click(m, x, y)
	if !m.review.submitting {
		t.Fatal("click on Allow once did not submit the decision")
	}

	// A review that does not fit offers no Allow button until the user reaches its end.
	m = testModel(120, 9)
	m.data = core.Snapshot{Workers: []core.Worker{{ID: "w", Repository: "/r", Status: "awaiting approval", RequestIDs: []string{"r"}}},
		Requests: map[string]core.Request{"r": {Approvals: []core.Approval{{ID: "approval_2", State: "pending",
			Operation: codex.Operation{Kind: "fileChange", Changes: []codex.FileChange{{Path: "a", Diff: strings.Repeat("+line\n", 20)}}}}}}}}
	next, _ := m.trigger("review")
	m = next.(model)
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Allow once") {
		t.Fatalf("Allow once shown before the end of the review:\n%s", text)
	}
	if next, _ = m.trigger("allow"); next.(model).review.submitting {
		t.Fatal("allow accepted before the end of the review")
	}
}

func TestModelSaveLeavesNarrowFooterActionsAvailable(t *testing.T) {
	m := testModel(50, 24)
	m.data.Workers[0].Status = "awaiting approval"
	request := m.data.Requests["r2"]
	request.Approvals = []core.Approval{{
		ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "go test ./..."},
	}}
	m.data.Requests["r2"] = request

	m.modelPicker = &modelPicker{workerID: "w1", saving: true}
	saved, _ := m.Update(modelSavedMessage{picker: m.modelPicker})
	m = saved.(model)
	find(t, m, "Model change queued")

	for _, action := range []struct {
		label  string
		opened func(model) bool
	}{
		{"F4 review", func(m model) bool { return m.review != nil }},
		{"?", func(m model) bool { return m.help != nil }},
	} {
		t.Run(action.label, func(t *testing.T) {
			footerStart := m.height - m.footerHeight()
			for row, line := range screen(m)[footerStart:] {
				x := strings.Index(line, action.label)
				if x < 0 {
					continue
				}

				if next := click(m, lipgloss.Width(line[:x]), footerStart+row); !action.opened(next) {
					t.Fatalf("click on %q did not open the dialog", action.label)
				}
				return
			}

			t.Fatalf("footer lacks %q", action.label)
		})
	}
}

// TestDumpScreens writes colored frames for visual review when
// DUMP_SCREENS names a directory.
func TestDumpScreens(t *testing.T) {
	dir := os.Getenv("DUMP_SCREENS")
	if dir == "" {
		t.Skip("set DUMP_SCREENS to write frames")
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	lipgloss.SetHasDarkBackground(true)
	m := testModel(120, 32)
	m.expandedGroups[toolGroupKey{workerID: "w1", requestID: "r1", turnID: "t", itemID: "i"}] = true
	m.focusedGroups["w1"] = toolGroupKey{workerID: "w1", requestID: "r1", turnID: "t", itemID: "i"}
	m.data.Workers[0].Status = "awaiting approval"
	m.data.Workers = append(m.data.Workers, core.Worker{ID: "w3", Repository: "/src/web", Status: "failed", LatestActivity: "Request failed"})
	request := m.data.Requests["r2"]
	request.Approvals = []core.Approval{{ID: "approval_7", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "go test -race ./...", Cwd: "/src/api", Purpose: "Run the race detector", Rights: "network access"}}}
	m.data.Requests["r2"] = request
	m.drafts["w1"] = draft{text: []rune("Please also update the README"), cursor: 29}
	if err := os.WriteFile(dir+"/main.ans", []byte(m.View()), 0600); err != nil {
		t.Fatal(err)
	}
	next, _ := m.trigger("review")
	if err := os.WriteFile(dir+"/review.ans", []byte(next.(model).View()), 0600); err != nil {
		t.Fatal(err)
	}
	m.data.Workers[0].Name, m.data.Workers[0].Kind = "API changes", "implementer"
	m.data.Workers[1].Name, m.data.Workers[1].Kind = "Docs audit", "reviewer"
	m.data.Workers[1].LatestActivity = "Summary ready"
	m.data.Workers[2].Name, m.data.Workers[2].Kind = "Web checks", "researcher"
	m.data.Workers[0].Usage = exampleWorkerUsage()
	request.Status, request.StartedAt = "working", time.Now().Add(-90*time.Second)
	m.data.Requests["r2"] = request
	if err := os.WriteFile(dir+"/worker-usage.ans", []byte(m.View()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/workers-wide.ans", []byte(m.View()), 0600); err != nil {
		t.Fatal(err)
	}
	narrow, _ := m.Update(tea.WindowSizeMsg{Width: 50, Height: 29})
	if err := os.WriteFile(dir+"/workers-narrow.ans", []byte(narrow.(model).View()), 0600); err != nil {
		t.Fatal(err)
	}

	lipgloss.SetHasDarkBackground(false)
	defer lipgloss.SetHasDarkBackground(true)
	if err := os.WriteFile(dir+"/latte.ans", []byte(m.View()), 0600); err != nil {
		t.Fatal(err)
	}
}
