package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func pressKeyType(m model, key tea.KeyType) (model, tea.Cmd) {
	next, cmd := m.Update(tea.KeyMsg{Type: key})
	return next.(model), cmd
}

func TestMouseKeyFreesAndCapturesTheMouse(t *testing.T) {
	m := testModel(120, 30)
	if m.mouseFree {
		t.Fatal("mouse capture must be on by default")
	}

	m, cmd := pressKeyType(m, tea.KeyCtrlQ)
	if !m.mouseFree {
		t.Fatal("the key did not free the mouse")
	}
	if got, want := fmt.Sprintf("%T", cmd()), fmt.Sprintf("%T", tea.DisableMouse()); got != want {
		t.Errorf("command message %s, want %s", got, want)
	}
	footer := footerText(m)
	if !strings.Contains(footer, "mouse free") || !(strings.Contains(footer, "Ctrl+Q") || strings.Contains(footer, "⌃Q")) {
		t.Errorf("footer %q does not say the mouse is free and which key restores it", footer)
	}

	m, cmd = pressKeyType(m, tea.KeyCtrlQ)
	if m.mouseFree {
		t.Fatal("the second press did not capture the mouse again")
	}
	if got, want := fmt.Sprintf("%T", cmd()), fmt.Sprintf("%T", tea.EnableMouseCellMotion()); got != want {
		t.Errorf("command message %s, want %s", got, want)
	}
	if footer := footerText(m); strings.Contains(footer, "mouse free") {
		t.Errorf("footer %q still says the mouse is free", footer)
	}
}

func TestMouseKeyWorksInEveryView(t *testing.T) {
	views := map[string]func(model) model{
		"help":  func(m model) model { m.openHelp(); return m },
		"inbox": func(m model) model { m.inboxOpen = true; return m },
		"rename": func(m model) model {
			m.openRename()
			return m
		},
	}
	for name, open := range views {
		m, _ := pressKeyType(open(testModel(120, 30)), tea.KeyCtrlQ)
		if !m.mouseFree {
			t.Errorf("%s: the key did not free the mouse", name)
		}
	}
}

func TestMouseFreeReminderKeepsDialogAndCancelKeys(t *testing.T) {
	m := testModel(70, 24)
	m.mouseFree = true

	if footer := footerText(m); !strings.Contains(footer, "mouse free") {
		t.Errorf("main footer %q lacks the reminder", footer)
	}

	confirm := shortcut(m, tea.KeyF1)
	if footer := footerText(confirm); !strings.Contains(footer, "Enter") || !strings.Contains(footer, "Esc") {
		t.Errorf("close confirmation lost a key to the reminder: %q", footer)
	}

	m.data.Workers[0].Status = "working"
	if footer := footerText(m); !strings.Contains(footer, "cancel") {
		t.Errorf("working footer lost cancel to the reminder: %q", footer)
	}

	m = pendingApproval(m)
	if footer := footerText(m); !strings.Contains(footer, "cancel") || !strings.Contains(footer, "review") {
		t.Errorf("approval footer lost a key to the reminder: %q", footer)
	}
}

// copyReply presses the copy key and delivers the result of its command.
func copyReply(t *testing.T, m model) model {
	t.Helper()
	m, cmd := pressKeyType(m, tea.KeyCtrlW)
	if cmd == nil {
		return m
	}

	next, _ := m.Update(cmd())
	return next.(model)
}

func fakeClipboard(copied *[]string, viaTerminal bool, err error) clipboardFunc {
	return func(_ context.Context, text string) (bool, error) {
		*copied = append(*copied, text)
		return viaTerminal, err
	}
}

func TestCopyKeyHandsPlainReplyToTheClipboard(t *testing.T) {
	m := testModel(120, 30)
	request := m.data.Requests["r1"]
	request.Reply = "\x1b[1mDone\x1b[0m.\n\nSecond paragraph\x07."
	m.data.Requests["r1"] = request

	var copied []string
	m.clipboard = fakeClipboard(&copied, false, nil)

	if !strings.Contains(footerText(m), "copy reply") {
		t.Errorf("footer %q does not offer copy reply", footerText(m))
	}

	m = copyReply(t, m)
	if len(copied) != 1 || copied[0] != "Done.\n\nSecond paragraph." {
		t.Errorf("copied %q", copied)
	}
	find(t, m, "Reply copied")
}

func TestCopyKeyDoesNotBlockUpdate(t *testing.T) {
	m := testModel(120, 30)
	var copied []string
	m.clipboard = fakeClipboard(&copied, false, nil)

	_, cmd := pressKeyType(m, tea.KeyCtrlW)
	if len(copied) != 0 || cmd == nil {
		t.Errorf("the copy ran inside Update: copied %q, cmd %v", copied, cmd)
	}
}

func TestCopyKeySaysWhenOnlyTheTerminalWasAsked(t *testing.T) {
	m := testModel(120, 30)
	var copied []string
	m.clipboard = fakeClipboard(&copied, true, nil)

	find(t, copyReply(t, m), "Reply sent to the terminal clipboard")
}

func TestCopyKeyUsesTheLatestReply(t *testing.T) {
	m := testModel(120, 30)
	m.data.Requests["r4"] = core.Request{Receipt: core.Receipt{WorkerID: "w1", RequestID: "r4"}, Reply: "Newest."}
	m.data.Requests["r5"] = core.Request{Receipt: core.Receipt{WorkerID: "w1", RequestID: "r5"}, Status: "queued"}
	m.data.Workers[0].RequestIDs = []string{"r1", "r2", "r4", "r5"}

	var copied []string
	m.clipboard = fakeClipboard(&copied, false, nil)
	copyReply(t, m)
	if len(copied) != 1 || copied[0] != "Newest." {
		t.Errorf("copied %q", copied)
	}
}

func TestCopyKeyReportsAWorkerWithoutReply(t *testing.T) {
	m := testModel(120, 30)
	m.data.Workers[0].RequestIDs = []string{"r2"}
	var copied []string
	m.clipboard = fakeClipboard(&copied, false, nil)

	if strings.Contains(footerText(m), "copy reply") {
		t.Errorf("footer %q offers copy reply without a reply", footerText(m))
	}

	m = copyReply(t, m)
	if len(copied) != 0 {
		t.Error("the clipboard was used without a reply")
	}
	find(t, m, "No reply to copy")
}

func TestCopyKeyReportsAClipboardError(t *testing.T) {
	m := testModel(120, 30)
	var copied []string
	m.clipboard = fakeClipboard(&copied, false, errors.New("pbcopy failed"))

	find(t, copyReply(t, m), "Copy reply: pbcopy failed")
}

func TestCopyKeyWorksInTheInbox(t *testing.T) {
	m := testModel(120, 30)
	m.inboxOpen = true
	var copied []string
	m.clipboard = fakeClipboard(&copied, false, nil)

	copyReply(t, m)
	if len(copied) != 1 || copied[0] != "Done." {
		t.Errorf("copied %q", copied)
	}
}

func TestOSC52SequenceCarriesTheText(t *testing.T) {
	if got, want := osc52("hi"), "\x1b]52;c;aGk=\x07"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOSC52RefusesAHugeReplyAndWritesNothing(t *testing.T) {
	var terminal bytes.Buffer
	_, err := terminalClipboard(&terminal)(context.Background(), strings.Repeat("x", maxOSC52Bytes+1))
	if err == nil || terminal.Len() != 0 {
		t.Errorf("err %v, wrote %d bytes", err, terminal.Len())
	}

	viaTerminal, err := terminalClipboard(&terminal)(context.Background(), "hi")
	if err != nil || !viaTerminal || terminal.String() != osc52("hi") {
		t.Errorf("viaTerminal %v, err %v, wrote %q", viaTerminal, err, terminal.String())
	}
}
