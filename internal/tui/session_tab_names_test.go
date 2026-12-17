package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const (
	firstSessionTitle  = "App-Weiterentwicklung überdenken"
	secondSessionTitle = "Retro und Inbox umbauen"
)

// threeSessionModel has one shared service and two private sessions with long names.
func threeSessionModel(width, height int) model {
	m := testModel(width, height)
	m.sessions = []sessionTab{
		{info: local.SessionInfo{ID: "shared", Label: "Shared"}},
		{info: local.SessionInfo{ID: "private-1", Label: firstSessionTitle}},
		{info: local.SessionInfo{ID: "private-2", Label: secondSessionTitle}},
	}
	m.current = "shared"
	m.data = core.Snapshot{}
	return m
}

func TestNarrowHeaderKeepsTheMarkersOfEveryTab(t *testing.T) {
	m := threeSessionModel(54, 24)
	m.sessions[0].approvals = 1
	m.sessions[1].working = 2
	m.sessions[2].approvals = 3
	header := screen(m)[0]

	// The current tab counts its own workers, so only the two others show theirs.
	for _, want := range []string{"●2", "◉3", "App", "Ret", "inbox", "archive"} {
		if !strings.Contains(header, want) {
			t.Errorf("header lacks %q:\n%s", want, header)
		}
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
		pane := strings.Contains(line, "╭") && (strings.Contains(line, "Workers") || strings.Contains(line, "WORKERS") || strings.Contains(line, firstSessionTitle[:5]))
		if strings.Contains(line, "WORKERS ·") || pane {
			return line
		}
	}

	return ""
}

func TestSelectedTabShowsItsFullNameOnTheMainScreenAndTheInbox(t *testing.T) {
	const label = firstSessionTitle
	for _, width := range []int{50, 80, 150} {
		m := threeSessionModel(width, 30)
		x := -1
		for _, tab := range m.headerTabs() {
			if tab.action == "session:private-1" {
				x = tab.x + 1
			}
		}
		m = click(m, x, 0)
		if m.current != "private-1" {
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
			start := strings.Index(line, label[:5])
			if start < 0 || !strings.Contains(line[start:], "…") {
				t.Errorf("%d columns, %s: title lacks the label:\n%s", width, name, line)
			}
		}
	}
}
