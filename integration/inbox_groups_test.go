package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// screenGrid is a small terminal: it replays what the TUI wrote to the
// terminal and keeps the text of every cell, so a test can read the screen as
// the user sees it. It understands what Bubble Tea's renderer sends in the
// alternate screen: text, carriage return, line feed, cursor movement, erasing
// and styling, which it ignores.
type screenGrid struct {
	rows, columns int
	cells         [][]string
	row, column   int
}

func newScreenGrid(rows, columns int) *screenGrid {
	grid := &screenGrid{rows: rows, columns: columns, cells: make([][]string, rows)}
	for row := range grid.cells {
		grid.cells[row] = make([]string, columns)
	}

	return grid
}

// renderScreen replays raw terminal output and returns the screen as text, one
// line per row without trailing spaces.
func renderScreen(raw string, rows, columns int) string {
	grid := newScreenGrid(rows, columns)
	data := []rune(raw)
	for index := 0; index < len(data); index++ {
		switch r := data[index]; {
		case r == '\x1b':
			index = grid.escape(data, index)
		case r == '\r':
			grid.column = 0
		case r == '\n':
			grid.row = min(grid.row+1, rows-1)
		case r == '\b':
			grid.column = max(0, grid.column-1)
		case r < ' ' || r == 0x7f:
		default:
			grid.put(r)
		}
	}

	lines := make([]string, rows)
	for row, cells := range grid.cells {
		var line strings.Builder
		for _, cell := range cells {
			if cell == "" {
				cell = " "
			}
			line.WriteString(cell)
		}
		lines[row] = strings.TrimRight(line.String(), " ")
	}

	return strings.Join(lines, "\n")
}

func (g *screenGrid) put(r rune) {
	width := ansi.StringWidth(string(r))
	if width == 0 || g.column+width > g.columns {
		return
	}

	g.cells[g.row][g.column] = string(r)
	for extra := 1; extra < width; extra++ {
		g.cells[g.row][g.column+extra] = "\x00"
	}
	g.column += width
}

// escape handles the sequence that starts at data[start] and returns the
// index of its last rune.
func (g *screenGrid) escape(data []rune, start int) int {
	if start+1 >= len(data) {
		return start
	}

	switch data[start+1] {
	case '[':
		end := start + 2
		for end < len(data) && (data[end] < '@' || data[end] > '~') {
			end++
		}
		if end >= len(data) {
			return len(data) - 1
		}
		g.control(string(data[start+2:end]), data[end])
		return end
	case ']', 'P', '_', '^', 'X':
		// A string ends with BEL or ESC \.
		for end := start + 2; end < len(data); end++ {
			if data[end] == '\a' {
				return end
			}
			if data[end] == '\x1b' && end+1 < len(data) && data[end+1] == '\\' {
				return end + 1
			}
		}
		return len(data) - 1
	case '(', ')', '*', '+':
		return min(start+2, len(data)-1)
	default:
		return start + 1
	}
}

// control applies a CSI sequence: the cursor movements and erasures the
// renderer uses. Anything else, such as colors and modes, changes no cell.
func (g *screenGrid) control(parameters string, final rune) {
	if strings.ContainsAny(parameters, "?<=>") {
		return
	}

	numbers := []int{}
	for _, part := range strings.Split(parameters, ";") {
		number, _ := strconv.Atoi(part)
		numbers = append(numbers, number)
	}
	count := max(1, numbers[0])
	switch final {
	case 'A':
		g.row = max(0, g.row-count)
	case 'B':
		g.row = min(g.rows-1, g.row+count)
	case 'C':
		g.column = min(g.columns-1, g.column+count)
	case 'D':
		g.column = max(0, g.column-count)
	case 'G':
		g.column = min(g.columns-1, count-1)
	case 'd':
		g.row = min(g.rows-1, count-1)
	case 'H', 'f':
		g.row = min(g.rows-1, count-1)
		g.column = 0
		if len(numbers) > 1 {
			g.column = min(g.columns-1, max(1, numbers[1])-1)
		}
	case 'J':
		g.erase(numbers[0], true)
	case 'K':
		g.erase(numbers[0], false)
	}
}

// erase clears part of the screen (screen) or of the cursor's line, after the
// cursor (mode 0), before it (1) or all of it (2).
func (g *screenGrid) erase(mode int, screen bool) {
	clear := func(row, from, to int) {
		for column := from; column < to; column++ {
			g.cells[row][column] = ""
		}
	}
	switch {
	case !screen && mode == 0:
		clear(g.row, g.column, g.columns)
	case !screen && mode == 1:
		clear(g.row, 0, g.column+1)
	case !screen:
		clear(g.row, 0, g.columns)
	case mode == 0:
		clear(g.row, g.column, g.columns)
		for row := g.row + 1; row < g.rows; row++ {
			clear(row, 0, g.columns)
		}
	case mode == 1:
		for row := 0; row < g.row; row++ {
			clear(row, 0, g.columns)
		}
		clear(g.row, 0, g.column+1)
	default:
		for row := range g.rows {
			clear(row, 0, g.columns)
		}
	}
}

func (o *terminalOutput) raw() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// screen is the terminal's screen now, as text.
func (o *terminalOutput) screen(rows, columns int) string {
	return strings.ReplaceAll(renderScreen(o.raw(), rows, columns), "\x00", "")
}

// expectScreen waits until the screen satisfies ready and returns it.
func (o *terminalOutput) expectScreen(t *testing.T, rows, columns int, description string, ready func(screen string) bool) string {
	t.Helper()
	deadline := time.After(30 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if screen := o.screen(rows, columns); ready(screen) {
			return screen
		}
		select {
		case <-deadline:
			t.Fatalf("the screen never showed %s:\n%s", description, o.screen(rows, columns))
		case <-tick.C:
		}
	}
}

func screenHas(texts ...string) func(string) bool {
	return func(screen string) bool {
		for _, text := range texts {
			if !strings.Contains(screen, text) {
				return false
			}
		}

		return true
	}
}

func rowOf(screen, text string) int {
	for row, line := range strings.Split(screen, "\n") {
		if strings.Contains(line, text) {
			return row
		}
	}

	return -1
}

// saveScreenshot appends a screen to the look check's file for the width, in
// the directory named by BETTER_ORCHESTRATOR_SCREENSHOT_DIR; without it the
// test only checks the screens.
func saveScreenshot(t *testing.T, columns int, title, screen string) {
	t.Helper()
	directory := os.Getenv("BETTER_ORCHESTRATOR_SCREENSHOT_DIR")
	if directory == "" {
		return
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(directory, fmt.Sprintf("inbox-%d.txt", columns))
	existing, _ := os.ReadFile(path)
	text := string(existing) + title + "\n" + strings.Repeat("=", len(title)) + "\n" + screen + "\n\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestInboxGroupsConversationsAndShowsSubagentsInARealTerminal runs the TUI
// against a real service. The shared service has workers of two conversations
// and an unowned one; a private session of a Claude conversation has a worker
// and Claude subagents, which only a session of the same Claude conversation
// can show.
func TestInboxGroupsConversationsAndShowsSubagentsInARealTerminal(t *testing.T) {
	h := newSessionFixture(t)
	if directory := os.Getenv("BETTER_ORCHESTRATOR_SCREENSHOT_DIR"); directory != "" {
		for _, columns := range []int{80, 150} {
			_ = os.Remove(filepath.Join(directory, fmt.Sprintf("inbox-%d.txt", columns)))
		}
	}

	release := inClaudeConversation(h, deliveryOwnerSession)
	docs := inClaudeConversation(h, deliveryOtherSession)
	var started []testReceipt
	start := func(caller *harness, name, label string) {
		arguments := []string{"start", "--repo", h.repo, "--task", independent}
		if label != "" {
			arguments = append(arguments, "--conversation-label", label)
		}
		receipt := cliJSON[testReceipt](caller, arguments...)
		mustOutput(t, h, "rename", "--worker", receipt.WorkerID, "--name", name)
		started = append(started, receipt)
	}
	start(release, "Audit the parser", "Release audit")
	start(release, "Audit the lexer", "")
	start(docs, "Rewrite the guide", "Docs review")
	start(h, "Unowned check", "")
	for _, receipt := range started {
		waitForDeliveryWorkerReady(h, receipt.WorkerID)
	}

	// The Claude conversation: a private session, one worker, two subagents.
	const claudeID = "look-check-claude"
	claude := inClaudeConversation(h, claudeID)
	claude.env = append(claude.env, "BETTER_ORCHESTRATOR_SESSION=")
	session := connectSession(claude, "Claude conversation")
	private := mcpJSON[sessionInfo](claude, session, "session_info", struct{}{})
	mcpJSON[testReceipt](claude, session, "start_worker", map[string]any{"repository": h.repo, "task": independent})
	for _, agent := range []struct{ id, kind, description string }{
		{"agent-parse", "Explore", "Find the parser entry points"},
		{"agent-plan", "Plan", "Design the cache"},
	} {
		runTerminalClaudeHook(claude, map[string]any{
			"session_id": claudeID, "cwd": h.repo, "agent_id": agent.id, "agent_type": agent.kind,
			"hook_event_name":  "SubagentStart",
			"background_tasks": []map[string]any{{"id": agent.id, "description": agent.description}},
		})
	}
	runTerminalClaudeHook(claude, map[string]any{
		"session_id": claudeID, "cwd": h.repo, "agent_id": "agent-plan", "agent_type": "Plan",
		"hook_event_name": "SubagentStop", "last_assistant_message": "A cache keyed by file hash.",
		"background_tasks": []map[string]any{{"id": "agent-plan", "description": "Design the cache"}},
	})

	for _, columns := range []int{150, 80} {
		const rows = 34
		t.Run(strconv.Itoa(columns), func(t *testing.T) {
			// The shared service: the table groups by conversation.
			terminal := openTerminalWith(h, rows, uint16(columns), "tui", "--session", "shared")
			screen := terminal.expectScreen(t, rows, columns, "the workers", screenHas("Release audit"))
			if !strings.Contains(screen, "WORKERS ·") {
				terminal.typeKeys(t, "\x0c")
			}
			screen = terminal.expectScreen(t, rows, columns, "the Inbox table with its headers",
				screenHas("WORKERS · all 4", "▾ Release audit", "▾ Docs review", "▾ No conversation"))
			if order := []int{rowOf(screen, "▾ Release audit"), rowOf(screen, "Audit the parser"), rowOf(screen, "▾ Docs review"),
				rowOf(screen, "Rewrite the guide"), rowOf(screen, "▾ No conversation"), rowOf(screen, "Unowned check")}; !slices.IsSorted(order) || slices.Contains(order, -1) {
				t.Fatalf("headers and rows are out of order %v:\n%s", order, screen)
			}
			saveScreenshot(t, columns, fmt.Sprintf("Shared service, %d columns: two conversations and an unowned worker", columns), screen)

			// Ctrl+G folds the section of the selected worker.
			terminal.typeKeys(t, "\x07")
			screen = terminal.expectScreen(t, rows, columns, "a folded section", screenHas("▸ "))
			saveScreenshot(t, columns, fmt.Sprintf("Shared service, %d columns: after Ctrl+G on the selected worker", columns), screen)

			// A Claude conversation's own session: its worker and its subagents.
			terminal = openTerminalWith(h, rows, uint16(columns), "tui", "--session", private.ID)
			screen = terminal.expectScreen(t, rows, columns, "the private session's workers", func(screen string) bool {
				return strings.Contains(screen, "WORKERS ·") || strings.Contains(screen, "╭─ Workers")
			})
			if !strings.Contains(screen, "WORKERS ·") {
				terminal.typeKeys(t, "\x0c")
			}
			screen = terminal.expectScreen(t, rows, columns, "the subagents in the Inbox", screenHas("WORKERS · all 1", "Claude subagents", "Explore", "Plan", "ready"))
			if order := []int{rowOf(screen, "WORKERS ·"), rowOf(screen, "Claude subagents"), rowOf(screen, "Explore"), rowOf(screen, "Plan")}; !slices.IsSorted(order) || slices.Contains(order, -1) {
				t.Fatalf("the subagents are not below the workers %v:\n%s", order, screen)
			}
			saveScreenshot(t, columns, fmt.Sprintf("Claude conversation session, %d columns: a worker and two subagents (one finished)", columns), screen)

			// Down to the first subagent: its history shows below.
			terminal.typeKeys(t, "\x1b[B")
			screen = terminal.expectScreen(t, rows, columns, "the subagent's history", screenHas("Agent ID · agent-"))
			saveScreenshot(t, columns, fmt.Sprintf("Claude conversation session, %d columns: a subagent selected", columns), screen)
		})
	}
}

func mustOutput(t *testing.T, h *harness, args ...string) []byte {
	t.Helper()
	output, err := h.command(args...).CombinedOutput()
	if err != nil {
		t.Fatalf("CLI %v: %v\n%s", args, err, output)
	}

	return output
}
