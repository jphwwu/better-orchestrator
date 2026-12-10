package tui

import (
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
		m := testModel(160, 30)
		m = typeText(m, "also check the tests")
		m, cmd := keyOf(m, key)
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
