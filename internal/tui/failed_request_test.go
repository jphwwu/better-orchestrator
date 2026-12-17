package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const failureCause = "OpenCode session/prompt failed (ACP code -32603): Insufficient balance"

// failedWorkerModel selects a worker whose only request failed, as after the
// first prompt of a worker started on an unavailable model.
func failedWorkerModel(width, height int, runtime core.Runtime) model {
	m := testModel(width, height)
	m.data.Workers = []core.Worker{{
		ID: "w9", Repository: "/src/api", Role: "writing", Runtime: runtime, Status: "ready",
		LatestActivity: "Request failed", LatestRequestID: "r9", RequestIDs: []string{"r9"},
	}}
	m.data.Requests = map[string]core.Request{"r9": {
		Receipt: core.Receipt{WorkerID: "w9", RequestID: "r9"}, Task: "Implement ticket 02.", Sender: core.Coordinator,
		Status: "failed", Error: failureCause + "\nsecond line with details",
	}}
	m.data.Workers[0].Name = "sp-02"
	m.selected = 0
	return m
}

func TestFailedRequestShowsItsCauseInTheListAndAtTheTopOfTheHistory(t *testing.T) {
	for _, size := range [][2]int{{120, 30}, {80, 24}, {50, 20}} {
		m := failedWorkerModel(size[0], size[1], core.RuntimeOpenCode)
		text := strings.Join(screen(m), "\n")
		for _, want := range []string{"✕ OpenCode session", "✕ Request failed", "Ctrl+R retry"} {
			if !strings.Contains(text, want) {
				t.Errorf("%dx%d: screen lacks %q:\n%s", size[0], size[1], want, text)
			}
		}
		history := m.geometry().history
		var lines []string
		for _, row := range screen(m)[history.y+1 : history.y+history.h-1] {
			lines = append(lines, strings.TrimSpace(ansi.Cut(row, history.x+2, history.x+history.w-2)))
		}

		if !strings.Contains(strings.Join(lines, " "), failureCause) {
			t.Errorf("%dx%d: pinned history lacks the full cause: %v", size[0], size[1], lines)
		}

	}

	m := failedWorkerModel(120, 30, core.RuntimeOpenCode)
	lines := screen(m)
	top := strings.Join(lines[2:12], "\n")
	for _, want := range []string{"✕ Request failed", "Insufficient balance", "Ctrl+R retry"} {
		if !strings.Contains(top, want) {
			t.Errorf("top of the history lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
}

func TestListShowsOnlyTheFirstLineOfTheCause(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeOpenCode)
	geometry := m.geometry()
	list := strings.Join(m.workerList(geometry.workers.w-4, geometry), "\n")
	if !strings.Contains(list, "✕ OpenCode session/prompt") || strings.Contains(list, "second line") {
		t.Fatalf("worker list = %q", list)
	}
}

func TestHealthyWorkerKeepsItsActivityAndOffersNoRetry(t *testing.T) {
	m := testModel(120, 30)
	text := strings.Join(screen(m), "\n")
	if strings.Contains(text, "Ctrl+R retry") || strings.Contains(text, "Request failed") {
		t.Fatalf("healthy workers show failure actions:\n%s", text)
	}
	if next, cmd := m.trigger("retry"); cmd != nil || next.(model).attentionNotice == "" {
		t.Fatalf("retry on a healthy worker returned %v and notice %q", cmd, next.(model).attentionNotice)
	}
}

func TestFooterOffersRetryAndRestartForAFailedWorker(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeCodex)
	find(t, m, "Ctrl+R retry")
	find(t, m, "F8 restart")
	find(t, m, "F1 close")

	x, y := footerButtonPosition(t, m, "retry")
	if !click(m, x, y).retrying["w9"] {
		t.Fatal("click on retry did not start it")
	}
}

func TestRetryRunsTheFailedRequestAgain(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeCodex)
	next, cmd := m.trigger("retry")
	if cmd == nil || !next.(model).retrying["w9"] {
		t.Fatalf("retry returned cmd %v, retrying %v", cmd, next.(model).retrying)
	}

	// A second press while the first is in flight does nothing.
	if _, again := next.(model).trigger("retry"); again != nil {
		t.Fatal("retry started twice")
	}

	done, _ := next.(model).Update(retryMessage{workerID: "w9", requestID: "retry"})
	if done.(model).retrying["w9"] {
		t.Fatal("retry still pending after the result")
	}
	failed, _ := shortcut(m, tea.KeyCtrlR).Update(retryMessage{workerID: "w9", err: errTest("worker was closed")})
	if !strings.Contains(failed.(model).attentionNotice, "worker was closed") {
		t.Fatalf("notice = %q", failed.(model).attentionNotice)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func TestF8OnAFailedCodexWorkerRestartsWithAnotherModel(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeCodex)
	next, cmd := m.trigger("model-picker")
	m = next.(model)
	if m.modelPicker == nil || !m.modelPicker.restart || cmd == nil {
		t.Fatalf("picker = %+v", m.modelPicker)
	}
	if title := strings.Join(screen(m), "\n"); !strings.Contains(title, "Restart failed request") {
		t.Fatalf("picker title lacks the restart wording:\n%s", title)
	}

	saved, _ := m.Update(modelSavedMessage{picker: m.modelPicker})
	if notice := saved.(model).modelNotice; notice != "Request restarted" {
		t.Fatalf("notice = %q", notice)
	}
}

func TestF8OnAHealthyWorkerStillQueuesAModelChange(t *testing.T) {
	m := testModel(120, 30)
	next, _ := m.trigger("model-picker")
	if picker := next.(model).modelPicker; picker == nil || picker.restart {
		t.Fatalf("picker = %+v", picker)
	}
}

func TestF8OnAFailedOpenCodeWorkerAsksForProviderAndModel(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeOpenCode)
	m.data.Workers[0].ModelSettings = codex.ModelSettings{Model: "opencode/glm-5.3"}
	next, _ := m.trigger("model-picker")
	m = next.(model)
	if m.restart == nil || m.modelPicker != nil {
		t.Fatalf("restart dialog = %+v, picker = %+v", m.restart, m.modelPicker)
	}
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"Restart failed request", "provider/model", "opencode/glm-5.3", "Implement ticket 02."} {
		if !strings.Contains(text, want) {
			t.Errorf("dialog lacks %q:\n%s", want, text)
		}
	}

	// Editing the text and pressing Enter sends the restart.
	m.restart.text, m.restart.cursor = nil, 0
	for _, r := range "opencode-go/glm-5.3" {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(model)
	}
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || !m.restart.pending {
		t.Fatalf("enter returned cmd %v, dialog %+v", cmd, m.restart)
	}

	if esc, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc}); esc.(model).restart == nil {
		t.Fatal("Esc closed a dialog with a restart in flight")
	}

	failed, _ := m.Update(restartResult{dialog: m.restart, err: errTest("specify an OpenCode model as provider/model")})
	if failed.(model).restart == nil || failed.(model).restart.err == nil || failed.(model).restart.pending {
		t.Fatalf("failed restart closed the dialog: %+v", failed.(model).restart)
	}
	ok, _ := m.Update(restartResult{dialog: m.restart})
	if ok.(model).restart != nil || ok.(model).modelNotice != "Request restarted" {
		t.Fatalf("restart dialog stayed open or no notice: %+v / %q", ok.(model).restart, ok.(model).modelNotice)
	}
}

func TestEmptyOpenCodeModelIsNotSent(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeOpenCode)
	next, _ := m.trigger("model-picker")
	m = next.(model)
	m.restart.text, m.restart.cursor = nil, 0
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || next.(model).restart.err == nil {
		t.Fatalf("empty model returned cmd %v, dialog %+v", cmd, next.(model).restart)
	}
}

func TestRetryNoticeEndsWithItsRequest(t *testing.T) {
	for _, test := range []struct {
		name                  string
		status                string
		finishedBeforeReceipt bool
	}{
		{name: "success", status: "completed"},
		{name: "failure", status: "failed"},
		{name: "cancellation", status: "canceled"},
		{name: "finished before the receipt", status: "completed", finishedBeforeReceipt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := failedWorkerModel(80, 24, core.RuntimeCodex)
			m = shortcut(m, tea.KeyCtrlR)
			done := withRequests(m)
			done.Workers[0].LatestRequestID = "retry"
			done.Workers[0].RequestIDs = []string{"r9", "retry"}
			done.Requests["retry"] = core.Request{Receipt: core.Receipt{RequestID: "retry", WorkerID: "w9"}, Status: test.status}
			receipt := retryMessage{workerID: "w9", requestID: "retry"}
			if test.finishedBeforeReceipt {
				m = deliver(m, snapshot(m, done))
				if strings.Contains(strings.Join(screen(m), "\n"), "Retrying the failed request") {
					t.Fatal("the retry notice appeared before the service receipt")
				}
				m = deliver(m, receipt)
			} else {
				m = deliver(m, receipt)
				find(t, m, "Retrying the failed request")
				m = deliver(m, snapshotMessage{sessionID: m.current, unchanged: true})
				find(t, m, "Retrying the failed request")

				active := done
				active.Workers = slices.Clone(done.Workers)
				active.Workers[0].Status = "working"
				active.Requests = maps(done.Requests)
				request := active.Requests["retry"]
				request.Status = "working"
				active.Requests["retry"] = request
				m = deliver(m, snapshot(m, active))
				find(t, m, "Retrying the failed request")
				m = deliver(m, snapshot(m, done))
			}
			if strings.Contains(strings.Join(screen(m), "\n"), "Retrying the failed request") {
				t.Fatal("the retry notice stayed after the request ended")
			}
		})
	}
}

func TestRetryReceiptLeavesANewerNoticeInItsWindow(t *testing.T) {
	m := shortcut(failedWorkerModel(80, 24, core.RuntimeCodex), tea.KeyCtrlR)
	other := failedWorkerModel(80, 24, core.RuntimeCodex)

	m = deliver(m, copyResultMessage{label: "Reply"})
	other = deliver(other, copyResultMessage{label: "Command"})
	m = deliver(m, retryMessage{workerID: "w9", requestID: "retry"})
	find(t, m, "Reply copied")
	m = deliver(m, snapshot(m, core.Snapshot{}))
	other = deliver(other, snapshotMessage{sessionID: other.current, unchanged: true})
	find(t, m, "Reply copied")
	find(t, other, "Command copied")
}

func TestEmptySnapshotClearsTheRetryNoticeWhenItsWorkerIsGone(t *testing.T) {
	m := shortcut(failedWorkerModel(80, 24, core.RuntimeCodex), tea.KeyCtrlR)
	m = deliver(m, retryMessage{workerID: "w9", requestID: "retry"})
	find(t, m, "Retrying the failed request")
	m = deliver(m, snapshot(m, core.Snapshot{}))
	if strings.Contains(strings.Join(screen(m), "\n"), "Retrying the failed request") {
		t.Fatal("still announcing a retry for a worker that left")
	}
}

func TestRetryRefusalIsShownAfterAnInterveningNotice(t *testing.T) {
	m := shortcut(failedWorkerModel(80, 24, core.RuntimeCodex), tea.KeyCtrlR)
	m = deliver(m, copyResultMessage{label: "Reply"})
	find(t, m, "Reply copied")

	m = deliver(m, retryMessage{workerID: "w9", err: errTest("worker was closed")})
	find(t, m, "Retry: worker was closed")
	if m.retrying["w9"] {
		t.Fatal("the refused retry is still pending")
	}
}

func TestFailedRequestTheModelRefusedShowsTheRetryNote(t *testing.T) {
	m := failedWorkerModel(120, 30, core.RuntimeOpenCode)
	request := m.data.Requests["r9"]
	request.Error, request.ModelRefused = "the model github-copilot/x refused the request (ACP stop reason refusal)", true
	m.data.Requests["r9"] = request
	text := strings.Join(screen(m), "\n")
	if !strings.Contains(text, "The model refused this request, not Better Orchestrator") {
		t.Errorf("screen lacks the retry note:\n%s", text)
	}
}
