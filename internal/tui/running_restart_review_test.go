package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// withQueuedFollowUp adds a follow-up r8 that waits behind the working r7
// and is the worker's latest request.
func withQueuedFollowUp(m model) model {
	m.data.Workers[0].LatestRequestID = "r8"
	m.data.Workers[0].RequestIDs = []string{"r7", "r8"}
	m.data.Requests["r8"] = core.Request{Receipt: core.Receipt{WorkerID: "w7", RequestID: "r8"}, Task: "Follow up.", Status: "queued"}
	return m
}

func TestStalledWorkerWithAQueuedFollowUpKeepsItsCardAndRestart(t *testing.T) {
	m := withQueuedFollowUp(workingWorkerModel(core.RuntimeCodex, true))
	if cards := m.needsYouCards(); len(cards) != 1 || cards[0].requestID != "r7" {
		t.Fatalf("cards = %+v, want the stalled r7", cards)
	}
	find(t, m, "F8 restart on new model")
	next, _ := m.trigger("model-picker")
	if picker := next.(model).modelPicker; picker == nil || picker.running != "r7" {
		t.Fatalf("picker = %+v, want a restart of r7", picker)
	}
}

func TestStalledCardNamesTheKeyThatOpensItsRestart(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, true)
	m.inboxOpen = true
	find(t, m, "F4 restart on new model")
}

func TestStalledCardsComeAfterApprovalsAndQuestions(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, true)
	m.data.Workers = append(m.data.Workers, core.Worker{ID: "w2", Status: "awaiting approval", LatestRequestID: "r2", RequestIDs: []string{"r2"}})
	m.data.Requests["r2"] = core.Request{Receipt: core.Receipt{WorkerID: "w2", RequestID: "r2"}, Status: "working",
		Approvals: []core.Approval{{ID: "a2", State: "pending", RequestedAt: time.Now()}}}

	cards := m.needsYouCards()
	if len(cards) != 2 || cards[0].kind != approvalAttention || cards[1].kind != stalledAttention {
		t.Fatalf("cards = %+v, want the approval before the older stall", cards)
	}
}

func TestOpenRestartFollowsTheRequestWhenItStopsWorking(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, true)
	next, _ := m.trigger("model-picker")
	m = next.(model)
	m.modelPicker.load(codexCatalog(), nil)
	m.modelPicker.confirm = true

	data := m.data
	data.Requests = map[string]core.Request{"r7": {Receipt: core.Receipt{WorkerID: "w7", RequestID: "r7"}, Status: "completed"}}
	data.Workers = []core.Worker{data.Workers[0]}
	data.Workers[0].Status, data.Workers[0].Stalled = "ready", nil
	m.applySnapshot(data)
	if m.modelPicker == nil || m.modelPicker.running != "" || m.modelPicker.confirm || m.modelNotice == "" {
		t.Fatalf("picker after the request finished = %+v, notice %q", m.modelPicker, m.modelNotice)
	}

	o := workingWorkerModel(core.RuntimeOpenCode, false)
	next, _ = o.trigger("model-picker")
	o = next.(model)
	o.applySnapshot(data)
	if o.restart != nil || o.modelNotice == "" {
		t.Fatalf("restart dialog after the request finished = %+v, notice %q", o.restart, o.modelNotice)
	}
}

func TestConfirmationOfARestartNamesThePickersWorkerNotTheSelection(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, false)
	m.data.Workers[0].Role = "read-only"
	next, _ := m.trigger("model-picker")
	m = next.(model)
	m.modelPicker.load(codexCatalog(), nil)
	m.modelPicker.confirm = true
	// Another worker became the selection meanwhile.
	m.data.Workers = append(m.data.Workers, core.Worker{ID: "w1", Role: "writing", Status: "ready"})
	m.selected = 1

	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "WIP commit") || !strings.Contains(text, "runs the same task") {
		t.Fatalf("confirmation for a read-only worker:\n%s", text)
	}
}

func TestFailedRestartAfterTheDialogClosedShowsANotice(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, false)
	next, _ := m.Update(runningRestartMessage{picker: &modelPicker{}, err: errTest("the request finished meanwhile; use a follow-up")})
	if notice := next.(model).attentionNotice; !strings.Contains(notice, "finished meanwhile") {
		t.Fatalf("notice = %q", notice)
	}
}

func TestKeyHelpNamesTheRestartKeys(t *testing.T) {
	m := testModel(400, 30)
	var texts []string
	for _, line := range m.helpLines(400) {
		texts = append(texts, line.text)
	}
	text := strings.Join(texts, "\n")
	for _, want := range []string{"Restart the working request now, in the model picker", "restart a stalled worker"} {
		if !strings.Contains(text, want) {
			t.Errorf("key help lacks %q", want)
		}
	}
}
