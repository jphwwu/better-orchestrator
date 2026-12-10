package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestInterruptAndSendSendsTheDraftWithTheInterruptDelivery(t *testing.T) {
	m := testModel(120, 30)
	m = typeText(m, "stop and do this")

	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	if cmd == nil || !m.drafts["w1"].pending {
		t.Fatalf("Ctrl+J did not send the draft: pending %v, cmd %v", m.drafts["w1"].pending, cmd)
	}
	if got := messageInput("w1", "stop and do this", core.DeliveryInterrupt); got.Delivery != core.DeliveryInterrupt || got.WorkerID != "w1" || got.Task != "stop and do this" {
		t.Fatalf("message input = %+v", got)
	}
	if got := messageInput("w1", "later", ""); got.Delivery != "" {
		t.Fatalf("a plain send carries delivery %q", got.Delivery)
	}
}

func TestInterruptAndSendNeedsATextAndNoSendInFlight(t *testing.T) {
	m := testModel(120, 30)
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("Ctrl+J sent an empty draft")
	}

	m = typeText(m, "hello")
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	_, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	if cmd != nil {
		t.Fatal("Ctrl+J sent a draft whose send is still pending")
	}
}

func TestInterruptAndSendWaitsForAPendingCancellationLikeEnter(t *testing.T) {
	m := testModel(120, 30)
	m = typeText(m, "hello")
	m.cancellations["w1"] = cancellation{}
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("Ctrl+J sent while the worker is being canceled")
	}
}

func TestComposerHintNamesInterruptAndSendWhileTheWorkerHasWork(t *testing.T) {
	m := testModel(160, 30)
	if hint := m.composer(150); !strings.Contains(hint, m.keys.spelledCtrl("J")+" interrupts and sends") {
		t.Fatalf("composer of a working worker = %q", hint)
	}

	m.selectWorker(1)
	if hint := m.composer(150); strings.Contains(hint, "interrupts") {
		t.Fatalf("composer of an idle worker offers interrupt: %q", hint)
	}
}
