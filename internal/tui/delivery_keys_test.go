package tui

import (
	"bytes"
	"io"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// A Mac terminal types a character for Option unless it sends Option as
// Meta (German layout: Option+N types "~", Option+I types "⁄"), so send now
// and interrupt & send also need keys that every terminal sends.
var (
	ctrlSendNowKey   = tea.KeyMsg{Type: tea.KeyCtrlS}
	ctrlInterruptKey = tea.KeyMsg{Type: tea.KeyCtrlB}
)

func TestSendNowAndInterruptWorkWithoutOptionAsMeta(t *testing.T) {
	if mainKeyActions[ctrlSendNowKey.String()] != "send-now" || mainKeyActions[ctrlInterruptKey.String()] != "interrupt-send" {
		t.Fatalf("ctrl+s = %q, ctrl+b = %q", mainKeyActions[ctrlSendNowKey.String()], mainKeyActions[ctrlInterruptKey.String()])
	}
	if mainKeyActions[sendNowKey.String()] != "send-now" || mainKeyActions[interruptKey.String()] != "interrupt-send" {
		t.Fatal("the Option keys are no longer bound")
	}

	for _, key := range []tea.KeyMsg{ctrlSendNowKey, ctrlInterruptKey} {
		m := activeMessageModel(t, 160, 30)
		m = typeText(m, "also check the tests")
		m, cmd := keyOf(m, key)
		if key.String() == ctrlInterruptKey.String() || key.String() == interruptKey.String() {
			m, cmd = confirmDraftForTest(t, m, cmd)
		}
		if cmd == nil || !m.drafts["w1"].pending {
			t.Fatalf("%s did not send the draft", key)
		}
	}
}

func TestFooterNamesTheControlKeysForSendNowAndInterrupt(t *testing.T) {
	m := testModel(160, 30)
	m = typeText(m, "hello")

	for action, want := range map[string]string{"send-now": m.keys.ctrl("S"), "interrupt-send": m.keys.ctrl("B")} {
		button, ok := footerButton(m, action)
		if !ok || button.key != want {
			t.Fatalf("footer %s = %+v, %v; want key %q", action, button, ok, want)
		}
	}
}

func TestComposerHintOfAWorkingWorkerNamesEveryWayToSend(t *testing.T) {
	m := testModel(200, 30)
	hint := m.composer(190)
	for _, want := range []string{"Enter queues", m.keys.ctrl("S") + " sends now", m.keys.ctrl("B") + " interrupts and sends"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("composer of a working worker = %q, want %q", hint, want)
		}
	}

	m.data.Workers[0].SendNowUnavailable = "no steering"
	if hint := m.composer(190); strings.Contains(hint, "sends now") {
		t.Fatalf("composer offers send now where the runtime refuses it: %q", hint)
	}

	m.selectWorker(1)
	if hint := m.composer(190); !strings.Contains(hint, "Enter to send") || strings.Contains(hint, "sends now") {
		t.Fatalf("composer of an idle worker = %q", hint)
	}
}

// The Inbox has the same message input as the main screen, and its hint names
// the same keys, so they have to send from there too.
func TestSendNowAndInterruptSendFromTheInbox(t *testing.T) {
	for _, key := range []tea.KeyMsg{ctrlSendNowKey, ctrlInterruptKey, sendNowKey, interruptKey} {
		m := activeMessageModel(t, 160, 30)
		m.inboxOpen = true
		m = typeText(m, "also check the tests")
		m, cmd := keyOf(m, key)
		if key.String() == ctrlInterruptKey.String() || key.String() == interruptKey.String() {
			m, cmd = confirmDraftForTest(t, m, cmd)
		}
		if cmd == nil || !m.drafts["w1"].pending {
			t.Errorf("%s did not send the draft from the Inbox", key)
		}
	}
}

type keyRecorder struct{ keys *[]string }

func (r keyRecorder) Init() tea.Cmd { return nil }
func (r keyRecorder) View() string  { return "" }

func (r keyRecorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok {
		*r.keys = append(*r.keys, key.String())
		return r, tea.Quit
	}
	return r, nil
}

// A terminal sends Ctrl+S as 0x13 and Ctrl+B as 0x02. The other tests start
// from a KeyMsg, so this one covers the step from those bytes to the action.
func TestControlBytesOfTheTerminalReachSendNowAndInterrupt(t *testing.T) {
	for input, action := range map[byte]string{0x13: "send-now", 0x02: "interrupt-send"} {
		var keys []string
		program := tea.NewProgram(keyRecorder{keys: &keys},
			tea.WithInput(bytes.NewReader([]byte{input})), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
		if _, err := program.Run(); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 1 || mainKeyActions[keys[0]] != action {
			t.Fatalf("byte %#02x read as %q, want the key of %s", input, keys, action)
		}
	}
}
