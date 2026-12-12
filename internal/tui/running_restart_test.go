package tui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// workingWorkerModel selects a writer whose request r7 works, stalled when
// stalled is set.
func workingWorkerModel(runtime core.Runtime, stalled bool) model {
	m := testModel(120, 30)
	m.data.Workers = []core.Worker{{
		ID: "w7", Repository: "/src/api", Role: "writing", Runtime: runtime, Status: "working",
		LatestActivity: "working", LatestRequestID: "r7", RequestIDs: []string{"r7"},
		ModelSettings: codex.ModelSettings{Model: "gpt-old", Effort: "medium"},
	}}
	m.data.Requests = map[string]core.Request{"r7": {
		Receipt: core.Receipt{WorkerID: "w7", RequestID: "r7"}, Task: "Implement ticket 07.", Sender: core.Coordinator,
		Status: "working",
	}}
	m.data.Workers[0].Name = "sp-07"
	if stalled {
		m.data.Workers[0].Stalled = &core.Stall{Since: time.Now().Add(-12 * time.Minute), Seconds: 720, LimitSeconds: 600}
	}
	m.selected = 0
	return m
}

func codexCatalog() core.WorkerModelCatalog {
	efforts := []codex.ModelEffort{{Effort: "medium"}, {Effort: "high"}}
	return core.WorkerModelCatalog{
		Current: codex.ModelSettings{Model: "gpt-old", Effort: "medium"},
		Options: []codex.ModelOption{
			{Model: "gpt-old", SupportedEfforts: efforts, DefaultEffort: "medium"},
			{Model: "gpt-new", SupportedEfforts: efforts, DefaultEffort: "high"},
		},
	}
}

func pressKey(m model, msg tea.KeyMsg) (model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

func TestFooterNamesTheRestartOfAWorkingWorkerApartFromAFailedOne(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, false)
	find(t, m, "F8 restart on new model")
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "Ctrl+R retry") {
		t.Fatalf("a working worker offers the retry of a failed request:\n%s", text)
	}
	m.openHelp()
	if text := strings.Join(m.helpBody(), "\n"); !strings.Contains(text, "restart a working one") {
		t.Fatalf("key help does not name the restart of a working request:\n%s", text)
	}
}

func TestStalledCodexWorkerRestartsWithAnotherModelAfterAConfirmationThatNamesTheCancel(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, true)
	next, cmd := m.trigger("model-picker")
	m = next.(model)
	if m.modelPicker == nil || m.modelPicker.running != "r7" || m.modelPicker.restart || cmd == nil {
		t.Fatalf("picker = %+v", m.modelPicker)
	}
	m.modelPicker.load(codexCatalog(), nil)
	find(t, m, "Enter next request")
	find(t, m, "Ctrl+R restart now")

	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyCtrlR})
	if !m.modelPicker.confirm {
		t.Fatal("Ctrl+R in the picker did not ask for confirmation")
	}
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"gpt-new · high", "Cancels request r7", "WIP commit", "Enter cancel and restart"} {
		if !strings.Contains(text, want) {
			t.Errorf("confirmation lacks %q:\n%s", want, text)
		}
	}

	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.modelPicker == nil || m.modelPicker.confirm {
		t.Fatalf("Esc in the confirmation left the picker: %+v", m.modelPicker)
	}
	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyCtrlR})
	m, cmd = pressKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !m.modelPicker.saving {
		t.Fatalf("Enter in the confirmation returned cmd %v, picker %+v", cmd, m.modelPicker)
	}

	refused, _ := m.Update(runningRestartMessage{picker: m.modelPicker, err: errTest("already restarted as w8/r8")})
	if text := strings.Join(screen(refused.(model)), "\n"); !strings.Contains(text, "already restarted as w8/r8") {
		t.Fatalf("the refusal is not shown:\n%s", text)
	}
	done, _ := m.Update(runningRestartMessage{picker: m.modelPicker, result: core.RestartResult{WorkerID: "w8", RequestID: "r8", WIPCommit: "abc1234def"}})
	if done.(model).modelPicker != nil || !strings.Contains(done.(model).modelNotice, "w8") || !strings.Contains(done.(model).modelNotice, "abc1234") {
		t.Fatalf("after the restart: picker %+v, notice %q", done.(model).modelPicker, done.(model).modelNotice)
	}
}

func TestEnterInThePickerOfAWorkingWorkerStillQueuesTheModel(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, false)
	next, _ := m.trigger("model-picker")
	m = next.(model)
	m.modelPicker.load(codexCatalog(), nil)
	m, cmd := pressKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || m.modelPicker.confirm || !m.modelPicker.saving {
		t.Fatalf("Enter returned cmd %v, picker %+v", cmd, m.modelPicker)
	}
}

func TestCodexRestartPickerOffersFamilyAlongsidePinnedModels(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, false)
	next, _ := m.trigger("model-picker")
	m = next.(model)
	catalog := codexCatalog()
	catalog.Families = []codex.ModelOption{{
		Model: "astra", SupportedEfforts: []codex.ModelEffort{{Effort: "high"}}, DefaultEffort: "high",
	}}
	m.modelPicker.load(catalog, nil)
	find(t, m, "Next gpt-old · medium")
	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyDown})
	find(t, m, "Next gpt-new · high")
	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyDown})
	find(t, m, "Next astra · high")
	m, _ = pressKey(m, tea.KeyMsg{Type: tea.KeyCtrlR})
	find(t, m, "astra · high")
	find(t, m, "Cancels request r7")
}

func TestWorkingOpenCodeWorkerTypesTheModelThenConfirmsTheCancel(t *testing.T) {
	m := workingWorkerModel(core.RuntimeOpenCode, false)
	next, _ := m.trigger("model-picker")
	m = next.(model)
	if m.restart == nil || m.restart.running != "r7" {
		t.Fatalf("restart dialog = %+v", m.restart)
	}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "Restart working request") {
		t.Fatalf("dialog title:\n%s", text)
	}

	m.restart.text, m.restart.cursor = []rune("opencode-go/glm-5.3"), len("opencode-go/glm-5.3")
	m, cmd := pressKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !m.restart.confirm {
		t.Fatalf("first Enter returned cmd %v, dialog %+v", cmd, m.restart)
	}
	find(t, m, "Cancels request r7")
	m, cmd = pressKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !m.restart.pending {
		t.Fatalf("second Enter returned cmd %v, dialog %+v", cmd, m.restart)
	}
	refused, _ := m.Update(runningRestartMessage{dialog: m.restart, err: errTest("worker restart refused: another conversation owns it")})
	if r := refused.(model).restart; r == nil || r.pending || r.err == nil {
		t.Fatalf("refusal: %+v", r)
	}
}

func TestInboxListsAStalledWorkerUntilTheStallEnds(t *testing.T) {
	m := workingWorkerModel(core.RuntimeCodex, true)
	m.inboxOpen = true
	cards := m.needsYouCards()
	if len(cards) != 1 || cards[0].kind != stalledAttention {
		t.Fatalf("cards = %+v", cards)
	}
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"stalled", "No answer from the model provider for 12 min", "F4 restart on new model"} {
		if !strings.Contains(text, want) {
			t.Errorf("Inbox lacks %q:\n%s", want, text)
		}
	}
	next, cmd := m.trigger("inbox-review")
	if next.(model).modelPicker == nil || cmd == nil {
		t.Fatal("F4 on a stalled card does not open the model picker")
	}

	m.data.Workers[0].Stalled = nil
	if cards := m.needsYouCards(); len(cards) != 0 {
		t.Fatalf("a recovered worker keeps its card: %+v", cards)
	}
}

func TestStallNotifiesThroughTheTerminal(t *testing.T) {
	m, terminal := attentionNotificationModel(&claimingService{granted: true})
	deliverAttention(m, core.WorkerAttention{ID: "attention_stall", Kind: core.AttentionStalled, WorkerID: "w3", WorkerName: "Publisher", Notify: true})
	if want := "Publisher in website is stalled"; !bytes.Contains(terminal.Bytes(), []byte(want)) {
		t.Fatalf("terminal output = %q, want %q", terminal.String(), want)
	}
}
