package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// sendNowKey is Alt+N.
var sendNowKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}, Alt: true}

func footerButton(m model, action string) (button, bool) {
	for _, button := range m.footerCandidates() {
		if button.action == action {
			return button, true
		}
	}
	return button{}, false
}

func TestSendNowSendsTheDraftIntoTheRunningTurn(t *testing.T) {
	m := testModel(120, 30)
	if mainKeyActions[sendNowKey.String()] != "send-now" {
		t.Fatalf("Alt+N is bound to %q", mainKeyActions[sendNowKey.String()])
	}
	m = typeText(m, "also check the tests")

	m, cmd := keyOf(m, sendNowKey)
	if cmd == nil || !m.drafts["w1"].pending {
		t.Fatalf("Alt+N did not send the draft: pending %v, cmd %v", m.drafts["w1"].pending, cmd)
	}
	if got := messageInput("w1", "also check the tests", core.DeliveryNow); got.Delivery != core.DeliveryNow {
		t.Fatalf("message input = %+v", got)
	}
}

func TestSendNowIsDisabledForAWorkerWhoseRuntimeCannotTakeIt(t *testing.T) {
	m := testModel(160, 30)
	m = typeText(m, "also check the tests")
	if button, ok := footerButton(m, "send-now"); !ok || !strings.Contains(button.label, "send now") || strings.Contains(button.label, "unavailable") {
		t.Fatalf("footer of a worker that takes messages = %+v, %v", button, ok)
	}

	m.data.Workers[0].SendNowUnavailable = "reads its task as plain text"
	button, ok := footerButton(m, "send-now")
	if !ok || button.key != "" || !strings.Contains(button.label, "unavailable") {
		t.Fatalf("footer of a worker that cannot take messages = %+v, %v; want a disabled send now", button, ok)
	}
	m, cmd := keyOf(m, sendNowKey)
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("Alt+N sent to a worker whose runtime cannot take a message mid-turn")
	}
	if !strings.Contains(m.attentionNotice, "cannot take a message mid-turn") || !strings.Contains(m.attentionNotice, m.keys.ctrl("B")) {
		t.Fatalf("notice = %q, want the reason and the alternatives", m.attentionNotice)
	}
}

func TestSendNowWaitsForNothingOnAnIdleWorker(t *testing.T) {
	m := testModel(160, 30)
	m.selectWorker(1)
	if _, ok := footerButton(m, "send-now"); ok {
		t.Fatal("the footer offers send now for an idle worker")
	}
}
