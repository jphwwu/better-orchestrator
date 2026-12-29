package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/doctor"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const directPreviewLabel = "Direct CLI preview"
const emptyScopeHint = "No session has a worker of this repository. Press F12 to show all repositories."

func (m model) setupShown() bool {
	if !m.discovered || m.discoverErr != nil || m.combinedConversations() {
		return false
	}
	if m.current == "" {
		return m.requested == "" && !m.discoverIncomplete && len(m.allTabs) == 0
	}
	tab, ok := m.currentTab()
	return ok && m.sessionEmpty && !m.scopeActive() && len(m.data.Workers) == 0 &&
		len(tab.snapshot().Workers) == 0 && len(tab.subagents) == 0
}

func (m model) claudeRegistration() string {
	return doctor.ClaudeSharedRegistration(m.executable, "user")
}

func (m model) directPreviewLines() []string {
	lines := []string{
		local.BinaryAssignment(m.executable),
		`"$BO_BIN" start --preview --runtime codex --role writing --repo "$PWD"`,
	}
	// The service runs --check in the macOS host sandbox.
	if m.keys.mac {
		lines = append(lines, `--check "test -s HELLO.md"`)
	}
	return append(lines, `--task "Write HELLO.md and commit it"`)
}

// setupLines only renders instructions. Copying a command uses its original,
// unwrapped text. The user runs the commands in another terminal.
func (m model) setupLines(width int) []string {
	s := m.theme()
	heading := "No running sessions yet"
	if m.current != "" {
		heading = "No live workers in this session"
	}
	lines := []string{s.accent.Render(heading)}
	if m.current != "" && m.closedWorkers > 0 {
		lines = append(lines, s.muted.Render(m.emptyListText()))
	}
	lines = append(lines,
		s.bold.Render("Direct CLI · better-orchestrator start · "+m.keys.ctrl("P")+" Copy preview"),
		s.text.Render("Codex works without Claude Code or MCP."),
		s.text.Render("Sign in: codex login · copilot login"),
		s.bold.Render("Optional chat · MCP"),
		s.text.Render("Coordinator: your chat. Workers: task agents."),
		s.text.Render(m.keys.ctrl("W")+" Copy Claude Code command"),
		s.bold.Render("Offline demo · better-orchestrator demo"),
		s.text.Render("In another terminal, preview in a disposable Git repo with a commit."),
		s.text.Render("Preview shows settings without a worker or model request."),
		s.text.Render("Remove --preview to start and use your subscription or API billing."),
		s.text.Render("Codex can also read files outside this project."),
	)
	preview := m.directPreviewLines()
	lines = append(lines, s.bold.Render(clean(preview[0])))
	command := preview[1:]
	for i, line := range command {
		if i > 0 {
			line = "  " + line
		}
		if i < len(command)-1 {
			line += ` \`
		}
		lines = append(lines, s.bold.Render(line))
	}
	if m.keys.mac {
		lines = append(lines, s.text.Render("Select the worker, F10: diff and check."))
	} else {
		lines = append(lines, s.text.Render("Select the worker, F10: diff. Copilot CLI workers and --check need macOS."))
	}

	lines = append(lines,
		"",
		s.bold.Render("Runtime sign-in"),
		s.text.Render("copilot login (Copilot CLI) · claude auth login (Claude Code)"),
		s.text.Render("opencode auth login (OpenCode provider)"),
		s.text.Render("For Copilot CLI, start with --runtime copilot."),
		"",
		s.bold.Render("Optional chat setup"),
		s.text.Render("Your coordinating agent starts workers and sends them tasks via MCP."),
		s.text.Render("Shared setup · "+m.keys.ctrl("W")+" copies the full Claude Code command:"),
		s.bold.Render(clean(m.claudeRegistration())),
		s.text.Render("Run better-orchestrator doctor for setup help and the Codex command."),
		s.text.Render("Then give your first task in the coordinating agent’s chat."),
		s.muted.Render("Direct CLI starts and mcp --shared use the shared service."),
		s.muted.Render("In a recognized chat, list shows its workers. list --all shows all."),
		s.muted.Render("For a private session, use mcp alone. Its workers stop on disconnect."),
		s.muted.Render("The TUI can supervise them. The CLI cannot control private workers."),
	)
	if m.scopeActive() {
		lines = append([]string{s.accent.Render("Showing " + m.scope.Name + " only"),
			s.muted.Render(emptyScopeHint), ""}, lines...)
	}

	var wrapped []string
	for _, line := range lines {
		wrapped = append(wrapped, strings.Split(ansi.Wrap(line, max(1, width), ""), "\n")...)
	}
	return wrapped
}

// The frame takes two rows. A scrolling page also needs one row for its keys.
func setupPageSize(area rect) int {
	return max(1, area.h-3)
}

func (m model) visibleSetup(area rect) []string {
	lines := m.setupLines(area.w - 4)
	if len(lines) <= area.h-2 {
		return lines
	}
	rows := setupPageSize(area)
	start := min(m.setupOffset, len(lines)-rows)
	s := m.theme()
	return append([]string{s.muted.Render("↑/↓ scroll setup")}, lines[start:start+rows]...)
}

func (m *model) scrollSetup(delta int) {
	area := m.geometry().body
	lines := m.setupLines(area.w - 4)
	maxOffset := 0
	if len(lines) > area.h-2 {
		maxOffset = len(lines) - setupPageSize(area)
	}
	start := min(m.setupOffset, maxOffset)
	m.setupOffset = min(maxOffset, max(0, start+delta))
}
