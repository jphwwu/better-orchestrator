package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func keyOf(m model, key tea.KeyType) (model, tea.Cmd) {
	next, cmd := m.Update(tea.KeyMsg{Type: key})
	return next.(model), cmd
}

func TestMouseKeyFreesAndCapturesTheMouse(t *testing.T) {
	m := testModel(120, 30)
	if m.mouseFree {
		t.Fatal("mouse capture must be on by default")
	}

	m, cmd := keyOf(m, tea.KeyCtrlQ)
	if !m.mouseFree {
		t.Fatal("the key did not free the mouse")
	}
	if got, want := fmt.Sprintf("%T", cmd()), fmt.Sprintf("%T", tea.DisableMouse()); got != want {
		t.Errorf("command message %s, want %s", got, want)
	}
	footer := footerText(m)
	if !strings.Contains(footer, "mouse is free") || !(strings.Contains(footer, "Ctrl+Q") || strings.Contains(footer, "⌃Q")) {
		t.Errorf("footer %q does not say the mouse is free and which key restores it", footer)
	}

	m, cmd = keyOf(m, tea.KeyCtrlQ)
	if m.mouseFree {
		t.Fatal("the second press did not capture the mouse again")
	}
	if got, want := fmt.Sprintf("%T", cmd()), fmt.Sprintf("%T", tea.EnableMouseCellMotion()); got != want {
		t.Errorf("command message %s, want %s", got, want)
	}
	if footer := footerText(m); strings.Contains(footer, "mouse is free") {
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
		m, _ := keyOf(open(testModel(120, 30)), tea.KeyCtrlQ)
		if !m.mouseFree {
			t.Errorf("%s: the key did not free the mouse", name)
		}
	}
}

func TestCopyKeyHandsPlainReplyToTheClipboard(t *testing.T) {
	m := testModel(120, 30)
	request := m.data.Requests["r1"]
	request.Reply = "\x1b[1mDone\x1b[0m.\n\nSecond paragraph\x07."
	m.data.Requests["r1"] = request

	var copied []string
	m.clipboard = func(text string) error { copied = append(copied, text); return nil }

	if !strings.Contains(footerText(m), "copy reply") {
		t.Errorf("footer %q does not offer copy reply", footerText(m))
	}

	m, _ = keyOf(m, tea.KeyCtrlW)
	if len(copied) != 1 || copied[0] != "Done.\n\nSecond paragraph." {
		t.Errorf("copied %q", copied)
	}
	find(t, m, "Reply copied")
}

func TestCopyKeyUsesTheLatestReply(t *testing.T) {
	m := testModel(120, 30)
	m.data.Requests["r4"] = core.Request{Receipt: core.Receipt{WorkerID: "w1", RequestID: "r4"}, Reply: "Newest."}
	m.data.Requests["r5"] = core.Request{Receipt: core.Receipt{WorkerID: "w1", RequestID: "r5"}, Status: "queued"}
	m.data.Workers[0].RequestIDs = []string{"r1", "r2", "r4", "r5"}

	var copied string
	m.clipboard = func(text string) error { copied = text; return nil }
	keyOf(m, tea.KeyCtrlW)
	if copied != "Newest." {
		t.Errorf("copied %q", copied)
	}
}

func TestCopyKeyReportsAWorkerWithoutReply(t *testing.T) {
	m := testModel(120, 30)
	m.data.Workers[0].RequestIDs = []string{"r2"}
	called := false
	m.clipboard = func(string) error { called = true; return nil }

	if strings.Contains(footerText(m), "copy reply") {
		t.Errorf("footer %q offers copy reply without a reply", footerText(m))
	}

	m, _ = keyOf(m, tea.KeyCtrlW)
	if called {
		t.Error("the clipboard was used without a reply")
	}
	find(t, m, "No reply to copy")
}

func TestCopyKeyReportsAClipboardError(t *testing.T) {
	m := testModel(120, 30)
	m.clipboard = func(string) error { return errors.New("pbcopy failed") }

	m, _ = keyOf(m, tea.KeyCtrlW)
	find(t, m, "Copy reply: pbcopy failed")
}

func TestCopyKeyWorksInTheInbox(t *testing.T) {
	m := testModel(120, 30)
	m.inboxOpen = true
	var copied string
	m.clipboard = func(text string) error { copied = text; return nil }

	keyOf(m, tea.KeyCtrlW)
	if copied != "Done." {
		t.Errorf("copied %q", copied)
	}
}

func TestOSC52SequenceCarriesTheText(t *testing.T) {
	if got, want := osc52("hi"), "\x1b]52;c;aGk=\x07"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
