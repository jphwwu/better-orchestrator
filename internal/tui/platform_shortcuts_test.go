package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func platformModel(width, height int, goos string) model {
	m := testModel(width, height)
	m.keys = notationFor(goos)
	return m
}

func approvalReviewModel(t *testing.T, width int, goos string) model {
	t.Helper()
	m := platformModel(width, 20, goos)
	m.data.Workers[0].Status = "awaiting approval"
	request := m.data.Requests["r2"]
	request.Approvals = []core.Approval{{ID: "approval_1", State: "pending", Sequence: 1,
		Operation: codex.Operation{Kind: "command", Command: "ls", Purpose: "List", Rights: "read"}}}
	m.data.Requests["r2"] = request
	next, _ := m.trigger("review")
	m = next.(model)
	if m.review == nil {
		t.Fatal("the approval review did not open")
	}

	return m
}

func TestStartupNotationFollowsTheProcessOperatingSystem(t *testing.T) {
	if got := notationFor("darwin").ctrl("K"); got != "⌃K" {
		t.Fatalf("macOS notation = %q", got)
	}
	if got := notationFor("linux").ctrl("K"); got != "Ctrl+K" {
		t.Fatalf("Linux notation = %q", got)
	}
}

func TestInspectSelectedShortcutMatchesInboxFooterAndHelp(t *testing.T) {
	for goos, key := range map[string]string{"darwin": "⌥R", "linux": "Alt+R"} {
		for _, width := range []int{50, 80, 150} {
			m := pendingApproval(platformModel(width, 24, goos))
			m.inboxOpen = true
			x, y := find(t, m, key+" inspect selected")
			if next := click(m, x, y); next.review == nil || next.review.requestID != "r2" {
				t.Fatalf("%s at %d columns: clicking %s did not open the selected approval", goos, width, key)
			}

			m.openHelp()
			if text := strings.Join(screen(m), "\n"); !helpShows(text, key, "Inspect a question") {
				t.Errorf("%s at %d columns: key help lacks %q for the selected worker:\n%s", goos, width, key, text)
			}
		}
	}
}

func TestOtherAltShortcutsInKeyHelpFollowThePlatform(t *testing.T) {
	for goos, keys := range map[string][]string{
		"darwin": {"⌥X", "⌥D", "⌃B/⌥I", "⌃S/⌥N", "⌥Backspace", "⌥↑/⌥↓", "⌥Enter", "⌥H", "⌥1", "⌥2", "⌥3", "⌥4"},
		"linux":  {"Alt+X", "Alt+D", "Ctrl+B/Alt+I", "Ctrl+S/Alt+N", "Alt+Backspace", "Alt+↑/Alt+↓", "Alt+Enter", "Alt+H", "Alt+1", "Alt+2", "Alt+3", "Alt+4"},
	} {
		for _, width := range []int{50, 80, 150} {
			m := platformModel(width, 24, goos)
			m.openHelp()
			shown := strings.Fields(readableHelp(m))
			for _, key := range keys {
				if !slices.Contains(shown, key) {
					t.Errorf("%s at %d columns: key help lacks %q", goos, width, key)
				}
			}
		}
	}
}

func TestCancelShortcutLabelFollowsThePlatform(t *testing.T) {
	for goos, label := range map[string]string{"darwin": "⌃K", "linux": "Ctrl+K"} {
		for _, width := range []int{50, 80} {
			m := platformModel(width, 20, goos)
			cancel, ok := cancelPlaced(m.footerPlaced())
			if !ok {
				t.Fatalf("%s at %d columns: the footer omitted Cancel worker", goos, width)
			}
			if !strings.Contains(screen(m)[m.height-m.footerHeight()], label+" ") {
				t.Fatalf("%s at %d columns: footer lacks %q:\n%s", goos, width, label, strings.Join(screen(m), "\n"))
			}
			if cancel.key != label {
				t.Fatalf("%s at %d columns: cancel key = %q, want %q", goos, width, cancel.key, label)
			}
		}
	}
}

func TestCancelButtonStaysVisibleAndAlignedDuringApprovalReview(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		for _, width := range []int{50, 80} {
			m := approvalReviewModel(t, width, goos)
			cancel, ok := cancelPlaced(m.footerPlaced())
			if !ok {
				t.Fatalf("%s at %d columns: the review footer omitted Cancel worker:\n%s", goos, width, strings.Join(screen(m), "\n"))
			}

			footer := screen(m)[m.height-1]
			rendered := cancel.key + " " + cancel.label
			x := strings.Index(footer, rendered)
			padding := 1
			if cancel.compact {
				padding = 0
			}
			if x < 0 || visibleWidth(footer[:x]) != cancel.x+padding {
				t.Fatalf("%s at %d columns: label %q is not drawn at the clickable x=%d:\n%s", goos, width, rendered, cancel.x, footer)
			}

			next, cmd := m.Update(tea.MouseMsg{X: cancel.x + cancel.w - 1, Y: m.height - 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if !asksToCancel(next.(model), "w1") || cmd != nil {
				t.Fatalf("%s at %d columns: clicking the last cell of Cancel worker did not ask to cancel", goos, width)
			}
		}
	}
}

func TestOtherControlShortcutsFollowThePlatform(t *testing.T) {
	// Check the key and its label together across the rendered help pages.
	labels := []string{"Quit, workers keep running", "Scroll", "Previous or next history entry", "Expand or collapse the selected history entry",
		"Fold or unfold a section", "Details of the worker", "Rendered or raw text", "Retry a failed request",
		"Cancel the worker's work", "Decline a question"}

	mac := platformModel(200, 96, "darwin")
	mac.openHelp()
	text := strings.Join(pagedHelpRows(mac), "\n")
	for index, key := range []string{"⌃C", "⌃U/⌃D", "⌃P/⌃N", "⌃O", "⌃G", "⌃E", "⌃T", "⌃R", "⌃K", "⌃X"} {
		if !helpShows(text, key, labels[index]) {
			t.Fatalf("macOS key help lacks %q next to %q:\n%s", key, labels[index], text)
		}
	}
	if strings.Contains(text, "^") || strings.Contains(text, "Ctrl+") {
		t.Fatalf("macOS key help still shows caret or Ctrl+ notation:\n%s", text)
	}

	linux := platformModel(200, 96, "linux")
	linux.openHelp()
	text = strings.Join(pagedHelpRows(linux), "\n")
	for index, key := range []string{"Ctrl+C", "Ctrl+U/D", "Ctrl+P/N", "Ctrl+O", "Ctrl+G", "Ctrl+E", "Ctrl+T", "Ctrl+R", "Ctrl+K", "Ctrl+X"} {
		if !helpShows(text, key, labels[index]) {
			t.Fatalf("Linux key help lacks %q next to %q:\n%s", key, labels[index], text)
		}
	}
	if strings.Contains(text, "⌃") {
		t.Fatalf("Linux key help shows the macOS notation:\n%s", text)
	}
}

// helpShows reports whether a line of the key help shows the key and, after
// the padding, the label.
func helpShows(text, key, label string) bool {
	for _, line := range strings.Split(text, "\n") {
		_, rest, found := strings.Cut(line, " "+key+" ")
		if found && strings.HasPrefix(strings.TrimLeft(rest, " "), label) {
			return true
		}
	}

	return false
}

func TestApprovalReviewScrollHintFollowsThePlatform(t *testing.T) {
	m := approvalReviewModel(t, 120, "darwin")
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "⌃U/⌃D scroll") || strings.Contains(text, "^") {
		t.Fatalf("review footer does not use Mac notation:\n%s", text)
	}
}

func TestWorktreeCleanupShortcutsFollowThePlatform(t *testing.T) {
	m := platformModel(120, 20, "darwin")
	m.cleanup = &cleanupReview{workerID: "w1"}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "⌃U/⌃D scroll") {
		t.Fatalf("cleanup footer does not use Mac notation:\n%s", text)
	}
}

func TestComposerSpellsOutThePhysicalCancelKeys(t *testing.T) {
	mac := platformModel(200, 20, "darwin")
	find(t, mac, "Control+K cancels this worker")

	linux := platformModel(120, 20, "linux")
	find(t, linux, "Ctrl+K cancels this worker")

	idle := platformModel(120, 20, "darwin")
	idle.selectWorker(1)
	if text := strings.Join(screen(idle), "\n"); strings.Contains(text, "cancels this worker") {
		t.Fatalf("an idle worker advertises cancellation:\n%s", text)
	}
}

func TestControlKeysCloseTheTUIWithoutCancelingWorkers(t *testing.T) {
	m := platformModel(80, 20, "darwin")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if len(next.(model).cancellations) != 0 {
		t.Fatal("Control+C canceled a worker")
	}
	if cmd == nil {
		t.Fatal("Control+C did not close the TUI")
	}
}

func cancelPlaced(buttons []placed) (placed, bool) {
	for _, b := range buttons {
		if b.action == "cancel" {
			return b, true
		}
	}

	return placed{}, false
}

func visibleWidth(text string) int {
	return lipgloss.Width(text)
}
