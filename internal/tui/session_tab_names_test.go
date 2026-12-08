package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const (
	firstClaudeTitle  = "App-Weiterentwicklung überdenken"
	secondClaudeTitle = "Retro und Inbox umbauen"
)

// threeSessionModel has one shared service and two Claude tabs with long titles.
func threeSessionModel(width, height int) model {
	m := testModel(width, height)
	m.sessions = []sessionTab{
		{info: local.SessionInfo{ID: "shared", Label: "Shared"}},
		{info: local.SessionInfo{ID: "claude-1", Label: "Claude · " + firstClaudeTitle}, nativeDirectory: "/src/api"},
		{info: local.SessionInfo{ID: "claude-2", Label: "Claude · " + secondClaudeTitle}, nativeDirectory: "/src/api"},
	}
	m.current = "shared"
	m.data = core.Snapshot{}
	return m
}

func TestNarrowHeaderShowsTheTitleOfEveryClaudeTab(t *testing.T) {
	for _, width := range []int{50, 80} {
		header := screen(threeSessionModel(width, 24))[0]
		for _, title := range []string{firstClaudeTitle, secondClaudeTitle} {
			if !strings.Contains(header, title[:6]) {
				t.Errorf("%d columns: header lacks the first six characters of %q:\n%s", width, title, header)
			}
		}
		if strings.Contains(header, "Claude ·") {
			t.Errorf("%d columns: Claude tabs keep their prefix:\n%s", width, header)
		}
	}
}

func TestNarrowHeaderKeepsTheMarkersOfEveryTab(t *testing.T) {
	m := threeSessionModel(50, 24)
	m.sessions[0].approvals = 1
	m.sessions[1].working = 2
	m.sessions[2].approvals = 3
	header := screen(m)[0]

	// The current tab counts its own workers, so only the two others show theirs.
	for _, want := range []string{"●2", "◉3", "◇App", "◇Retr", "inbox", "archive"} {
		if !strings.Contains(header, want) {
			t.Errorf("header lacks %q:\n%s", want, header)
		}
	}
}

func TestSelectedTabGetsTheRoomLeftAfterEveryTabKeptItsBase(t *testing.T) {
	const secondTitle = "Planner Orchestrator"
	// Characters of each Claude title that the header shows, by width and by
	// selected tab: [first Claude tab, second Claude tab]. Every tab first
	// gets six cells (the mark and five title characters); the selected one
	// gets the room that is left.
	type shown struct{ first, second int }
	want := map[int]map[string]shown{
		80: {"shared": {22, 7}, "claude-1": {25, 5}, "claude-2": {5, 20}},
		50: {"shared": {6, 5}, "claude-1": {6, 5}, "claude-2": {5, 6}},
	}
	for width, bySelected := range want {
		for selected, expected := range bySelected {
			m := threeSessionModel(width, 24)
			m.sessions[2].info.Label = "Claude · " + secondTitle
			m.current = selected
			header := screen(m)[0]

			if !strings.Contains(header, "Shared") {
				t.Errorf("%d columns, %s selected: Shared is cut:\n%s", width, selected, header)
			}
			got := shown{
				first:  titleCharacters(header, "◇", firstClaudeTitle),
				second: titleCharacters(header, "◇", secondTitle),
			}
			if got != expected {
				t.Errorf("%d columns, %s selected: title characters = %+v, want %+v:\n%s", width, selected, got, expected, header)
			}
		}
	}
}

// titleCharacters counts the characters of title that the header shows behind
// the mark (the cut may end in an ellipsis).
func titleCharacters(header, mark, title string) int {
	runes := []rune(title)
	for count := len(runes); count > 0; count-- {
		if strings.Contains(header, mark+string(runes[:count])) {
			return count
		}
	}

	return 0
}

func TestClaudeTabKeepsItsPrefixWhileTheWholeLabelFits(t *testing.T) {
	// Tabs that are not selected stop at 24 cells, so only the selected one has
	// room for its whole label.
	m := threeSessionModel(150, 24)
	m.current = "claude-2"
	header := screen(m)[0]

	if label := "Claude · " + secondClaudeTitle; !strings.Contains(header, label) {
		t.Errorf("header lacks %q:\n%s", label, header)
	}
}

func TestHeaderKeepsTheFullBrandWhileEveryTabFits(t *testing.T) {
	m := testModel(120, 24)
	if header := screen(m)[0]; !strings.Contains(header, "Better Orchestrator") {
		t.Errorf("header lost its brand although the tabs fit:\n%s", header)
	}
}

// titleLine is the first line that carries the pane title of the workers.
func titleLine(view string) string {
	for _, line := range strings.Split(ansi.Strip(view), "\n") {
		pane := strings.Contains(line, "╭") && (strings.Contains(line, "Workers") || strings.Contains(line, "WORKERS") || strings.Contains(line, "Claude"))
		if strings.Contains(line, "WORKERS ·") || pane {
			return line
		}
	}

	return ""
}

func TestSelectedTabShowsItsFullNameOnTheMainScreenAndTheInbox(t *testing.T) {
	const label = "Claude · " + secondClaudeTitle
	for _, width := range []int{50, 80, 150} {
		m := threeSessionModel(width, 30)
		x := -1
		for _, tab := range m.headerTabs() {
			if tab.action == "session:claude-2" {
				x = tab.x + 1
			}
		}
		m = click(m, x, 0)
		if m.current != "claude-2" {
			t.Fatalf("%d columns: click at %d selected %q", width, x, m.current)
		}

		for name, inbox := range map[string]bool{"main screen": false, "Inbox": true} {
			m.inboxOpen = inbox
			line := titleLine(m.View())
			if strings.Contains(line, label) {
				continue
			}

			// Cut only where the width ends: the text before the cut is the
			// label's start, and the cut is an ellipsis.
			start := strings.Index(line, "Claude")
			if start < 0 || !strings.Contains(line[start:], "…") {
				t.Errorf("%d columns, %s: title lacks the label:\n%s", width, name, line)
			}
		}
	}
}
