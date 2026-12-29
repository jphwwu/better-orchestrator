package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// The general view fixture shows a completed request and a queued one.
// Delivery into a running turn needs a real active request ID as well.
func activeMessageModel(t *testing.T, width, height int) model {
	t.Helper()
	m := testModel(width, height)
	m.ctx = t.Context()
	m.client = local.UserClientFor(local.SessionInfo{StateDir: t.TempDir()})
	r := m.data.Requests["r1"]
	r.Status, r.Reply = "working", ""
	m.data.Requests["r1"] = r
	m.data.Workers[0].LatestRequestID = "r2"
	return m
}

func confirmDraftForTest(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
	t.Helper()
	if cmd != nil || m.closeConfirmation == nil || m.closeConfirmation.interrupt == nil || m.drafts["w1"].pending {
		t.Fatal("interrupt did not wait for explicit confirmation")
	}
	next, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if d := next.drafts["w1"]; d.submission == nil || d.submission.input.Delivery != core.DeliveryInterrupt || d.submission.input.MessageTarget.Active != "r1" {
		t.Fatalf("wrong interrupt submission: %+v", d.submission)
	}
	return next, cmd
}

func TestComposerShowsTheActiveRequestAndDisambiguatesWorkerPrefixes(t *testing.T) {
	m := activeMessageModel(t, 120, 32)
	a, b := &m.data.Workers[0], &m.data.Workers[1]
	a.ID, b.ID = "worker_ABCDEFGH1", "worker_ABCDEFGH2"
	a.Name, b.Name = "Imports", "Imports"
	active := m.messageRecipient(*a, 74)
	for _, want := range []string{"ABCDEFGH1", "active r1", "Imports", "api"} {
		if !strings.Contains(active, want) {
			t.Fatalf("recipient %q lacks %q", active, want)
		}
	}
	if !strings.Contains(m.messageRecipient(*b, 74), "ABCDEFGH2") {
		t.Fatal("second worker has the same short ID")
	}
}

func TestComposerStaysPinnedAndPreservesMultilinePaste(t *testing.T) {
	m := activeMessageModel(t, 80, 24)
	r := m.data.Requests["r1"]
	r.Task = strings.Repeat("Long conversation\n", 60)
	m.data.Requests["r1"] = r
	m = typeText(m, "i")
	m = shortcut(m, tea.KeyCtrlJ)
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("second\r\nthird\x02\x13")})
	if cmd != nil || string(m.drafts["w1"].text) != "i\nsecond\nthird" || m.closeConfirmation != nil {
		t.Fatal("paste changed delivery or lost line breaks")
	}
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		m = deliver(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, key := range []tea.KeyType{tea.KeyPgUp, tea.KeyPgDown} {
			m = shortcut(m, key)
			fitsTheTerminal(t, m)
			rows := screen(m)
			last := m.height - m.footerHeight() - 2
			composer := strings.Join(rows[last-3:last+1], "\n")
			for _, want := range []string{"To w1", "Codex", "writing", "api", "Enter queue", "Ctrl+S", "Ctrl+B", "second", "› third"} {
				if !strings.Contains(composer, want) {
					t.Fatalf("%v: pinned input lacks %q:\n%s", size, want, composer)
				}
			}
			if m.composerRows() != 4 {
				t.Fatalf("reserved %d rows", m.composerRows())
			}
		}
	}
	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if d := m.drafts["w1"]; cmd == nil || d.submission == nil || d.submission.input.Task != "i\nsecond\nthird" || d.submission.input.Delivery != "" {
		t.Fatalf("Enter did not queue the exact draft: %+v", d)
	}
}

func TestComposerScopesDraftsAndLateResultsToTheirSession(t *testing.T) {
	m := activeMessageModel(t, 80, 24)
	for i := range m.sessions {
		m.sessions[i].data = withRequests(m)
		m.sessions[i].client = local.UserClientFor(local.SessionInfo{StateDir: t.TempDir()})
	}
	m = typeText(m, "first session")
	m = shortcut(m, tea.KeyCtrlS)
	submission := m.drafts["w1"].submission
	if submission == nil {
		t.Fatal("first session did not submit")
	}
	m.switchSession("b")
	m.selectWorker(0)
	if len(m.drafts) != 0 || strings.Contains(m.View(), "first session") {
		t.Fatal("session B exposed A's pending draft")
	}
	m = typeText(m, "other session")
	m = deliver(m, submittedMessage{submission: submission, err: context.Canceled})
	if d := m.drafts["w1"]; string(d.text) != "other session" || d.notice != "" {
		t.Fatalf("wrong result destination: %+v", d)
	}
	m.cancellations["w1"] = cancellation{sendAfter: true}
	m.switchSession("a")
	if d := m.drafts["w1"]; d.pending || d.notice != sendNowUnknownNotice || string(d.text) != "first session" {
		t.Fatalf("missing original draft: %+v", d)
	}
	next, cmd := m.Update(canceledMessage{sessionID: "b", workerID: "w1"})
	m = next.(model)
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("cancel response sent into another session")
	}
	m.switchSession("b")
	if string(m.drafts["w1"].text) != "other session" {
		t.Fatal("deferred message was lost")
	}
}

func TestComposerRequiresAnotherEnterWhenTheSameRequestFinishes(t *testing.T) {
	m := activeMessageModel(t, 120, 32)
	m.selectWorker(1)
	w := &m.data.Workers[1]
	w.LatestRequestID, w.Status = "r3", "working"
	r := m.data.Requests["r3"]
	r.Status, r.Reply = "working", ""
	m.data.Requests["r3"] = r
	m = typeText(m, "Follow up")
	original := *m.drafts["w2"].target
	m.selectWorker(0)

	finished := withRequests(m)
	finished.Workers[1].Status = "ready"
	r.Status, r.Reply = "completed", "Done"
	finished.Requests["r3"] = r
	m = deliver(m, snapshot(m, finished))
	m.selectWorker(1)
	expected := original
	expected.Active, expected.Status = "", "ready"
	if got := m.messageTarget(m.data.Workers[1]); original.Active != "r3" || original.Latest != "r3" || got != expected {
		t.Fatalf("unexpected target change from %+v to %+v", original, got)
	}

	enter := tea.KeyMsg{Type: tea.KeyEnter}
	m, cmd := keyOf(m, enter)
	if d := m.drafts["w2"]; cmd != nil || d.pending || d.submission != nil || string(d.text) != "Follow up" {
		t.Fatalf("first Enter sent or lost the draft: %+v", d)
	}
	find(t, m, "Target changed")
	find(t, m, "Enter to send a follow-up")
	m, cmd = keyOf(m, enter)
	d := m.drafts["w2"]
	if cmd == nil || !d.pending || d.submission == nil || d.submission.input.MessageTarget == nil ||
		*d.submission.input.MessageTarget != expected || d.submission.input.Delivery != "" || d.submission.input.Task != "Follow up" {
		t.Fatalf("second Enter did not start the checked follow-up: %+v", d)
	}
}

func TestComposerDoesNotSendAnAutomaticallySelectedDraft(t *testing.T) {
	m := activeMessageModel(t, 80, 24)
	m.selectWorker(1)
	m = typeText(m, "other")
	m.selectWorker(0)
	m = typeText(m, "original")
	data := withRequests(m)
	data.Workers = data.Workers[1:]
	m = deliver(m, snapshot(m, data))
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "w2" {
		t.Fatal("fixture did not advance to the next worker")
	}
	m = typeText(m, "more")
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || string(m.drafts["w2"].text) != "other" || string(m.drafts["w1"].text) != "original" {
		t.Fatal("late input edited or submitted another worker's message")
	}
	m = shortcut(m, tea.KeyEsc)
	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.drafts["w2"].submission.input.WorkerID != "w2" {
		t.Fatal("explicitly resumed draft did not send")
	}
}

func TestComposerInterruptCancelAndRevalidation(t *testing.T) {
	for name, change := range map[string]func(*model){
		"escape":       func(*model) {},
		"role":         func(m *model) { m.data.Workers[0].Role = "read-only" },
		"owner":        func(m *model) { m.data.Workers[0].OwnerID = "another" },
		"permission":   func(m *model) { m.data.Workers[0].AskApprovals = true },
		"request":      func(m *model) { r := m.data.Requests["r1"]; r.Status = "completed"; m.data.Requests["r1"] = r },
		"selection":    func(m *model) { m.selectWorker(1) },
		"runtime":      func(m *model) { m.data.Workers[0].InterruptUnavailable = "cannot resume" },
		"disconnected": func(m *model) { m.err = errors.New("connection lost") },
	} {
		t.Run(name, func(t *testing.T) {
			m := activeMessageModel(t, 80, 24)
			m = typeText(m, "redirect")
			m, cmd := keyOf(m, ctrlInterruptKey)
			if cmd != nil || m.closeConfirmation == nil {
				t.Fatal("interrupt did not wait")
			}
			for _, text := range []string{"To w1", "Stop r1", "queued requests", "lose session context", "redirect"} {
				find(t, m, text)
			}
			m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter, Paste: true})
			if cmd != nil || m.closeConfirmation == nil {
				t.Fatal("paste confirmed an interrupt")
			}
			change(&m)
			key := tea.KeyType(tea.KeyEnter)
			if name == "escape" {
				key = tea.KeyEsc
			}
			m, cmd = keyOf(m, tea.KeyMsg{Type: key})
			if cmd != nil || m.closeConfirmation != nil || m.drafts["w1"].pending || string(m.drafts["w1"].text) != "redirect" || len(m.cancellations) != 0 {
				t.Fatalf("unexpected effect: %+v", m.drafts)
			}
		})
	}
}

func TestComposerRejectsAmbiguousReceiptsAndNeverReplays(t *testing.T) {
	for _, key := range []tea.KeyMsg{ctrlSendNowKey, ctrlInterruptKey, {Type: tea.KeyEnter}} {
		t.Run(key.String(), func(t *testing.T) {
			m := activeMessageModel(t, 120, 32)
			m = typeText(m, "once")
			m, cmd := keyOf(m, key)
			if key.Type == tea.KeyCtrlB {
				m, cmd = confirmDraftForTest(t, m, cmd)
			}
			if cmd == nil {
				t.Fatal("no submission")
			}
			submission := m.drafts["w1"].submission
			receipt := core.Receipt{WorkerID: "w1", RequestID: "r1"}
			if key.Type == tea.KeyEnter {
				receipt.WorkerID = "another"
			}
			m = deliver(m, submittedMessage{submission: submission, receipt: receipt})
			for _, retry := range []tea.KeyMsg{ctrlSendNowKey, ctrlInterruptKey, {Type: tea.KeyEnter}} {
				m, cmd = keyOf(m, retry)
				if d := m.drafts["w1"]; cmd != nil || m.closeConfirmation != nil || d.pending || !strings.Contains(d.notice, "unknown") || string(d.text) != "once" {
					t.Fatalf("ambiguous %s retried via %s: %+v", key, retry, d)
				}
			}
		})
	}
}

func TestComposerLocalReceiptAndOlderService(t *testing.T) {
	for _, tc := range []struct {
		idle, old bool
		want      string
	}{{false, false, "Queued"}, {true, false, "Follow-up accepted"}, {false, true, "update the service"}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			m := activeMessageModel(t, 80, 24)
			if tc.idle {
				m.selectWorker(1)
			}
			w := m.data.Workers[m.selected]
			target := m.messageTarget(w)
			m.client = userSocketClient(t, http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				var body struct {
					core.SubmitInput
					Target *core.MessageTarget `json:"if_target"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Target == nil || *body.Target != target || body.WorkerID != w.ID || body.Task != "check" || body.Delivery != "" || r.URL.Path != "/requests" {
					t.Errorf("unexpected submission %+v: %v", body, err)
				}
				if tc.old {
					out.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(out).Encode(map[string]string{"error": `json: unknown field "if_target"`})
					return
				}
				json.NewEncoder(out).Encode(core.Receipt{WorkerID: w.ID, RequestID: "new"})
			}))
			m = typeText(m, "check")
			m, sent := run(m, tea.KeyMsg{Type: tea.KeyEnter})
			d := m.drafts[w.ID]
			if !sent || d.pending || (len(d.text) != 0) != tc.old || !strings.Contains(fmt.Sprint(d.notice, d.err), tc.want) {
				t.Fatalf("result %+v", d)
			}
		})
	}
}

func TestComposerUserEvidenceSurvivesFoldingAndLateContextLoss(t *testing.T) {
	m := activeMessageModel(t, 120, 32)
	r := m.data.Requests["r1"]
	r.SentNow = []core.SentNowMessage{{Sender: core.User, Text: "check imports", ConfirmedLate: true}}
	r.ToolGroups = []core.ToolGroup{{Kind: "message sent now", ItemID: "sent-now-1", Call: "check imports", Status: "completed"}}
	r.ContextLoss = &core.ContextLoss{ResendRequestID: "earlier"}
	for _, status := range []string{"working", "completed"} {
		r.Status = status
		m.data.Requests["r1"] = r
		history := ansi.Strip(strings.Join(m.historyLines(75).text, "\n"))
		if strings.Count(history, "User · sent now · confirmed late") != 1 || !strings.Contains(history, "check imports") || !strings.Contains(history, "Context lost") || !strings.Contains(history, "earlier") {
			t.Fatalf("%s evidence:\n%s", status, history)
		}
	}
}

func TestComposerFilterCannotSendTheNewRowsDraft(t *testing.T) {
	withoutSettings(t)
	m := activeMessageModel(t, 80, 24)
	m.inboxOpen = true
	m = typeText(m, "first")
	m.selectWorker(1)
	read := m.data.Requests["r3"]
	read.ResultRead = true
	m.data.Requests["r3"] = read
	m = typeText(m, "second")
	m = shortcut(m, tea.KeyCtrlF)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].ID != "w1" {
		t.Fatal("filter did not advance to the working worker")
	}
	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.drafts["w1"].pending || string(m.drafts["w1"].text) != "first" || string(m.drafts["w2"].text) != "second" {
		t.Fatal("filter transferred or sent a draft")
	}
}

func TestComposerOnlyReconcilesTheOriginalTurnAndKeepsEdits(t *testing.T) {
	m := activeMessageModel(t, 80, 24)
	m = typeText(m, "original")
	m = shortcut(m, tea.KeyCtrlS)
	submission := m.drafts["w1"].submission
	m = deliver(m, submittedMessage{submission: submission, err: context.Canceled})
	m = typeText(m, " plus edits")
	data := withRequests(m)
	message := core.SentNowMessage{Text: "original", Sender: core.User, SubmissionID: submission.input.SubmissionID, ConfirmedLate: true}
	next := data.Requests["r2"]
	next.SentNow = []core.SentNowMessage{message}
	data.Requests["r2"] = next
	m = deliver(m, snapshot(m, data))
	if d := m.drafts["w1"]; d.notice != sendNowUnknownNotice || d.submission != submission {
		t.Fatal("evidence on the wrong request confirmed a message")
	}
	data = withRequests(m)
	first := data.Requests["r1"]
	first.Status = "completed"
	first.SentNow = []core.SentNowMessage{message}
	data.Requests["r1"] = first
	m = deliver(m, snapshot(m, data))
	if d := m.drafts["w1"]; d.submission != nil || string(d.text) != "original plus edits" || !strings.Contains(d.notice, "confirmed late · r1") {
		t.Fatalf("late evidence replaced edits or was missed: %+v", d)
	}
}

func TestComposerDefersOnlyToTheSameWorkerAfterCancellation(t *testing.T) {
	for _, changed := range []bool{false, true} {
		m := activeMessageModel(t, 80, 24)
		m = typeText(m, "after cancellation")
		m.cancellations["w1"] = cancellation{}
		m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
		if cmd != nil || !m.cancellations["w1"].sendAfter {
			t.Fatal("did not wait for cancellation")
		}
		if changed {
			m.data.Workers[0].OwnerID = "different"
		}
		next, cmd := m.Update(canceledMessage{sessionID: m.current, workerID: "w1", requestIDs: []string{"r1", "r2"}})
		d := next.(model).drafts["w1"]
		if changed {
			if cmd != nil || d.pending || string(d.text) != "after cancellation" {
				t.Fatal("sent despite changed ownership")
			}
		} else if cmd == nil || !d.pending || d.submission.input.MessageTarget.Active != "" || d.submission.input.MessageTarget.Status != "ready" {
			t.Fatal("deferred message does not require the now idle worker")
		}
	}
}

func TestComposerLocksTurnKeysOnIdleAndUnavailableTargets(t *testing.T) {
	for name, prepare := range map[string]func(*model){
		"idle":        func(m *model) { m.selectWorker(1) },
		"archived":    func(m *model) { m.data.Workers[0].Closed = true },
		"unreachable": func(m *model) { m.err = errors.New("connection lost") },
		"reviewer":    func(m *model) { m.data.Workers[0].ReviewOf = "reviewed" },
		"blur":        func(m *model) { *m = deliver(*m, tea.BlurMsg{}) },
	} {
		t.Run(name, func(t *testing.T) {
			m := activeMessageModel(t, 120, 32)
			m = typeText(m, "first")
			m.selectWorker(1)
			m = typeText(m, "second")
			m.selectWorker(0)
			prepare(&m)
			for _, key := range []tea.KeyMsg{ctrlSendNowKey, ctrlInterruptKey, {Type: tea.KeyEnter}} {
				next, cmd := keyOf(m, key)
				if name == "idle" && key.Type == tea.KeyEnter {
					if cmd == nil || !next.drafts["w2"].pending {
						t.Fatal("Enter did not start a follow-up")
					}
					continue
				}
				if cmd != nil || next.closeConfirmation != nil || next.drafts["w1"].pending || next.drafts["w2"].pending {
					t.Fatalf("%s acted on %s", key, name)
				}
			}
		})
	}
}
