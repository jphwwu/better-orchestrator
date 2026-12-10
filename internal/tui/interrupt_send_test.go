package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// interruptKey is Alt+I. Ctrl+J is no choice: it is a bare line feed, which
// Shift+Enter mappings and pastes without bracketed paste can send.
var interruptKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}, Alt: true}

func TestInterruptAndSendSendsTheDraftWithTheInterruptDelivery(t *testing.T) {
	m := testModel(120, 30)
	m = typeText(m, "stop and do this")

	m, cmd := keyOf(m, interruptKey)
	if cmd == nil || !m.drafts["w1"].pending {
		t.Fatalf("Alt+I did not send the draft: pending %v, cmd %v", m.drafts["w1"].pending, cmd)
	}
	if got := messageInput("w1", "stop and do this", core.DeliveryInterrupt); got.Delivery != core.DeliveryInterrupt || got.WorkerID != "w1" || got.Task != "stop and do this" {
		t.Fatalf("message input = %+v", got)
	}
	if got := messageInput("w1", "later", ""); got.Delivery != "" {
		t.Fatalf("a plain send carries delivery %q", got.Delivery)
	}
}

func TestBareLineFeedAndEnterDoNotInterrupt(t *testing.T) {
	m := testModel(120, 30)
	m = typeText(m, "hello")
	if action, bound := mainKeyActions[tea.KeyMsg{Type: tea.KeyCtrlJ}.String()]; bound {
		t.Fatalf("a bare line feed is bound to %q", action)
	}
	if mainKeyActions[interruptKey.String()] != "interrupt-send" {
		t.Fatalf("Alt+I is bound to %q", mainKeyActions[interruptKey.String()])
	}
}

func TestInterruptAndSendNeedsATextAndNoSendInFlight(t *testing.T) {
	m := testModel(120, 30)
	m, cmd := keyOf(m, interruptKey)
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("Alt+I sent an empty draft")
	}

	m = typeText(m, "hello")
	m, _ = keyOf(m, interruptKey)
	_, cmd = keyOf(m, interruptKey)
	if cmd != nil {
		t.Fatal("Alt+I sent a draft whose send is still pending")
	}
}

func TestInterruptAndSendTellsWhyItWaitsForAPendingCancellation(t *testing.T) {
	m := testModel(120, 30)
	m = typeText(m, "hello")
	m.cancellations["w1"] = cancellation{}
	m, cmd := keyOf(m, interruptKey)
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("Alt+I sent while the worker is being canceled")
	}
	if !strings.Contains(m.attentionNotice, "being canceled") {
		t.Fatalf("notice = %q, want the reason", m.attentionNotice)
	}
}

func TestComposerHintNamesInterruptAndSendWhileTheWorkerHasWork(t *testing.T) {
	m := testModel(160, 30)
	if hint := m.composer(150); !strings.Contains(hint, m.keys.alt("I")+" interrupts and sends") {
		t.Fatalf("composer of a working worker = %q", hint)
	}

	m.selectWorker(1)
	if hint := m.composer(150); strings.Contains(hint, "interrupts") {
		t.Fatalf("composer of an idle worker offers interrupt: %q", hint)
	}
}

func TestFooterOffersInterruptAndSendOnlyWithAMessageToSend(t *testing.T) {
	m := testModel(160, 30)
	has := func() bool {
		for _, button := range m.footerCandidates() {
			if button.action == "interrupt-send" {
				return true
			}
		}
		return false
	}
	if has() {
		t.Fatal("the footer offers interrupt and send without a message")
	}
	m = typeText(m, "hello")
	if !has() {
		t.Fatal("the footer lacks interrupt and send for a working worker with a message")
	}
}
