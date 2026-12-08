package tui

import (
	"encoding/base64"
	"io"
	"os/exec"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// toggleMouse turns mouse capture off, so the terminal's own text selection
// works, and on again. Capture is on when the TUI starts.
func (m model) toggleMouse() (tea.Model, tea.Cmd) {
	m.mouseFree = !m.mouseFree
	if m.mouseFree {
		return m, tea.DisableMouse
	}

	return m, tea.EnableMouseCellMotion
}

// mouseFreeButton is the footer's reminder that capture is off.
func (m model) mouseFreeButton() button {
	label := "mouse is free (select text) · turn capture on"
	if m.isNarrow() {
		label = "mouse free"
	}

	return button{key: m.keys.ctrl("Q"), label: label, action: "mouse", compact: m.isNarrow()}
}

// lastReply is the plain text of the worker's most recent reply, without
// escape sequences and control characters.
func (m model) lastReply(worker core.Worker) (string, bool) {
	for index := len(worker.RequestIDs) - 1; index >= 0; index-- {
		reply := strings.TrimSpace(clean(m.data.Requests[worker.RequestIDs[index]].Reply))
		if reply != "" {
			return reply, true
		}
	}

	return "", false
}

// copyLastReply hands the selected worker's last reply to the clipboard and
// says in the footer what happened.
func (m *model) copyLastReply() {
	if !m.hasSelectedWorker() {
		return
	}

	reply, ok := m.lastReply(m.data.Workers[m.selected])
	switch {
	case !ok:
		m.attentionNotice = "No reply to copy"
	case m.clipboard == nil:
		m.attentionNotice = "Copy reply: no clipboard available"
	default:
		if err := m.clipboard(reply); err != nil {
			m.attentionNotice = "Copy reply: " + oneLine(err.Error())
			return
		}

		m.attentionNotice = "Reply copied"
	}
}

// systemClipboard copies through pbcopy on macOS when it is installed, and
// otherwise asks the terminal with an OSC 52 sequence.
func systemClipboard(terminal io.Writer) func(string) error {
	return func(text string) error {
		if runtime.GOOS == "darwin" {
			if path, err := exec.LookPath("pbcopy"); err == nil {
				command := exec.Command(path)
				command.Stdin = strings.NewReader(text)
				return command.Run()
			}
		}

		_, err := io.WriteString(terminal, osc52(text))
		return err
	}
}

func osc52(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}
