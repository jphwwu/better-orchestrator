package tui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	m := activeMessageModel(t, 120, 30)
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

func TestSendNowWaitsForConfirmationNearTheServiceDeadline(t *testing.T) {
	m := activeMessageModel(t, 120, 30)
	m.ctx = t.Context()
	m.client = userSocketClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input core.SubmitInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || r.Method != "POST" || r.URL.Path != "/requests" ||
			input.WorkerID != "w1" || input.Delivery != core.DeliveryNow || input.SubmissionID == "" || input.Task != "check the tests" {
			t.Errorf("unexpected submission: %s %s %+v, %v", r.Method, r.URL.Path, input, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		timer := time.NewTimer(core.SendNowConfirmationWindow - 500*time.Millisecond)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
			json.NewEncoder(w).Encode(core.Receipt{WorkerID: "w1", RequestID: "r1", SentIntoRunningRequest: true})
		}
	}))
	m = typeText(m, "check the tests")
	m, cmd := keyOf(m, sendNowKey)
	if cmd == nil {
		t.Fatal("Send now did not submit")
	}
	m = deliver(m, cmd())
	if draft := m.drafts["w1"]; draft.pending || len(draft.text) != 0 || !strings.Contains(draft.notice, "confirmed · r1") {
		t.Fatalf("draft after confirmation = %+v", draft)
	}
}

// The service hands over one message sent now at a time, so a message behind
// another sender's gets its confirmation up to two windows after it was sent.
// The TUI waits for a confirmation that comes later than one window.
func TestSendNowWaitsForAConfirmationLaterThanOneWindow(t *testing.T) {
	t.Parallel()
	m := activeMessageModel(t, 120, 30)
	m.ctx = t.Context()
	m.client = userSocketClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the body, so that the server notices a client that gives up.
		io.Copy(io.Discard, r.Body)
		timer := time.NewTimer(core.SendNowConfirmationWindow + 4*time.Second)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
		case <-timer.C:
			json.NewEncoder(w).Encode(core.Receipt{WorkerID: "w1", RequestID: "r1", SentIntoRunningRequest: true})
		}
	}))
	m = typeText(m, "check the tests")
	m, cmd := keyOf(m, sendNowKey)
	if cmd == nil {
		t.Fatal("Send now did not submit")
	}
	m = deliver(m, cmd())
	if draft := m.drafts["w1"]; draft.pending || len(draft.text) != 0 || !strings.Contains(draft.notice, "confirmed · r1") {
		t.Fatalf("draft after confirmation = %+v", draft)
	}
}

// A lost answer leaves the outcome open: the draft stays and the TUI does
// not send it again by itself.
func TestSendNowWithoutAnAnswerKeepsTheDraftAndDoesNotSendAgain(t *testing.T) {
	m := activeMessageModel(t, 120, 30)
	m.ctx = t.Context()
	var sent atomic.Int32
	m.client = userSocketClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		io.Copy(io.Discard, r.Body)
		// The service is gone before it answers.
		panic(http.ErrAbortHandler)
	}))
	m = typeText(m, "check the tests")
	m, cmd := keyOf(m, sendNowKey)
	if cmd == nil {
		t.Fatal("Send now did not submit")
	}
	next, follow := m.Update(cmd())
	m = next.(model)
	draft := m.drafts["w1"]
	if follow != nil || draft.pending || draft.err != nil || draft.notice != sendNowUnknownNotice || string(draft.text) != "check the tests" {
		t.Fatalf("draft after a lost answer = %+v", draft)
	}
	if got := sent.Load(); got != 1 {
		t.Fatalf("the service got the message %d times", got)
	}
}

func TestSendNowKeepsAmbiguousDraftsUntilTheirOwnConfirmation(t *testing.T) {
	m := activeMessageModel(t, 120, 30)
	m = typeText(m, "check the tests")
	m, _ = keyOf(m, sendNowKey)
	first := m.drafts["w1"].submission
	m.data.Workers[1].Status = "working"
	other := m.data.Requests["r3"]
	other.Status = "working"
	m.data.Requests["r3"] = other
	m.selectWorker(1)
	m = typeText(m, "check the tests")
	m, _ = keyOf(m, sendNowKey)
	second := m.drafts["w2"].submission
	if first == nil || second == nil || first.input.SubmissionID == second.input.SubmissionID {
		t.Fatal("the submissions lack distinct IDs")
	}

	next, cmd := m.Update(submittedMessage{submission: first, err: context.Canceled})
	m = next.(model)
	if draft := m.drafts["w1"]; cmd != nil || draft.pending || string(draft.text) != first.input.Task ||
		draft.notice != sendNowUnknownNotice || !m.drafts["w2"].pending {
		t.Fatalf("canceled response changed or repeated a draft: %+v", m.drafts)
	}
	m = deliver(m, submittedMessage{submission: second}) // Missing receipt.
	if draft := m.drafts["w2"]; draft.pending || draft.notice != sendNowUnknownNotice || string(draft.text) != second.input.Task {
		t.Fatalf("missing receipt confirmed a draft: %+v", draft)
	}

	request := m.data.Requests["r1"]
	request.SentNow = []core.SentNowMessage{{Text: first.input.Task, Sender: core.User, SubmissionID: "another-tuis-id", ConfirmedLate: true}}
	m.data.Requests["r1"] = request
	m.applySnapshot(m.data)
	if m.drafts["w1"].notice != sendNowUnknownNotice {
		t.Fatal("another TUI's identical text confirmed this draft")
	}
	request.SentNow[0].SubmissionID = first.input.SubmissionID
	m.applySnapshot(m.data)
	if draft := m.drafts["w1"]; len(draft.text) != 0 || !strings.Contains(draft.notice, "confirmed late · r1") {
		t.Fatalf("late confirmation did not reach the original worker's draft: %+v", draft)
	}
	if draft := m.drafts["w2"]; draft.notice != sendNowUnknownNotice || string(draft.text) != second.input.Task {
		t.Fatalf("late confirmation reached the selected worker's draft: %+v", draft)
	}
}

func TestSendNowKeepsTheDraftAfterRefusalOnEitherServiceVersion(t *testing.T) {
	for _, response := range []string{
		"send now refused: the running request ended",
		"only the coordinating agent can supply a submission ID",
	} {
		t.Run(response, func(t *testing.T) {
			m := activeMessageModel(t, 120, 30)
			m.ctx = t.Context()
			m.client = userSocketClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": response})
			}))
			m = typeText(m, "keep this")
			m, cmd := keyOf(m, sendNowKey)
			if cmd == nil {
				t.Fatal("Send now did not submit")
			}
			m = deliver(m, cmd())
			draft := m.drafts["w1"]
			if draft.pending || draft.submission != nil || draft.err == nil || string(draft.text) != "keep this" {
				t.Fatalf("refused draft = %+v", draft)
			}
			want := "the running request ended"
			if strings.HasPrefix(response, "only the coordinating agent") {
				want = "update the service"
			}
			if !strings.Contains(draft.err.Error(), want) {
				t.Fatalf("refusal = %v, want %q", draft.err, want)
			}
		})
	}
}
