package tui

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	// copyTimeout bounds how long pbcopy may take.
	copyTimeout = 5 * time.Second
	// maxOSC52Bytes is the largest reply written as an OSC 52 sequence;
	// terminals drop or truncate larger payloads.
	maxOSC52Bytes = 64 * 1024
)

// clipboardFunc puts text on the clipboard. viaTerminal is true when the text
// was only sent to the terminal, which the TUI cannot confirm.
type clipboardFunc func(ctx context.Context, text string) (viaTerminal bool, err error)

// copyResultMessage reports a finished copy.
type copyResultMessage struct {
	label       string
	viaTerminal bool
	err         error
}

// toggleMouse turns mouse capture off, so the terminal's own text selection
// works, and on again. Capture is on when the TUI starts.
func (m model) toggleMouse() (tea.Model, tea.Cmd) {
	m.mouseFree = !m.mouseFree
	if m.mouseFree {
		return m, tea.DisableMouse
	}

	return m, tea.EnableMouseCellMotion
}

// mouseFreeButton is the footer's short reminder that capture is off.
func (m model) mouseFreeButton() button {
	return button{key: m.keys.ctrl("Q"), label: "mouse free", action: "mouse", compact: true}
}

// hasReply tells whether the worker has a reply to copy. It does not clean
// the text, so the footer can ask on every render.
func (m model) hasReply(worker core.Worker) bool {
	for _, requestID := range worker.RequestIDs {
		if strings.TrimSpace(m.data.Requests[requestID].Reply) != "" {
			return true
		}
	}

	return false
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

// copyLastReply starts copying the selected worker's last reply. The notice
// line under the header, not the footer, reports the result: at once when
// there is nothing to copy, otherwise when the copy command finishes.
func (m *model) copyLastReply() tea.Cmd {
	reply, ok := m.lastReply(m.data.Workers[m.selected])
	if !ok {
		m.attentionNotice = "No reply to copy"
		return nil
	}

	return m.copyText("Reply", reply)
}

func (m model) copyText(label, text string) tea.Cmd {
	copyText := m.clipboard
	if copyText == nil {
		copyText = systemClipboard(m.terminal)
	}

	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), copyTimeout)
		defer cancel()

		viaTerminal, err := copyText(ctx, text)
		return copyResultMessage{label: label, viaTerminal: viaTerminal, err: err}
	}
}

func (m *model) finishCopy(msg copyResultMessage) {
	switch {
	case msg.err != nil && msg.label == directPreviewLabel:
		m.attentionNotice = "Preview copy failed. Type the displayed command by hand."
	case msg.err != nil:
		m.attentionNotice = "Copy " + strings.ToLower(msg.label) + ": " + oneLine(msg.err.Error())
	case msg.viaTerminal && msg.label == directPreviewLabel:
		m.attentionNotice = "Direct CLI preview sent to the terminal clipboard. If empty, type it by hand."
	case msg.viaTerminal:
		m.attentionNotice = msg.label + " sent to the terminal clipboard"
	default:
		m.attentionNotice = msg.label + " copied"
	}
}

// systemClipboard copies through pbcopy on macOS when it is installed, and
// otherwise asks the terminal with an OSC 52 sequence on the TUI's own
// terminal writer.
func systemClipboard(terminal io.Writer) clipboardFunc {
	viaTerminal := terminalClipboard(terminal)

	return func(ctx context.Context, text string) (bool, error) {
		if runtime.GOOS == "darwin" {
			if path, err := exec.LookPath("pbcopy"); err == nil {
				command := exec.CommandContext(ctx, path)
				command.Stdin = strings.NewReader(text)
				return false, command.Run()
			}
		}

		return viaTerminal(ctx, text)
	}
}

// terminalClipboard writes an OSC 52 sequence, which the TUI cannot confirm.
func terminalClipboard(terminal io.Writer) clipboardFunc {
	return func(_ context.Context, text string) (bool, error) {
		if terminal == nil {
			return false, fmt.Errorf("no clipboard available")
		}
		if len(text) > maxOSC52Bytes {
			return false, fmt.Errorf("reply is %d KB, too large for the terminal clipboard", len(text)/1024)
		}

		_, err := io.WriteString(terminal, osc52(text))
		return true, err
	}
}

func osc52(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}
