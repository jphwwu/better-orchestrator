package tui

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// claimingService answers the TUI's attention claims in place of a service.
type claimingService struct {
	granted bool
	claims  []string
}

func (s *claimingService) claim(_ context.Context, tab sessionTab, id string) (bool, error) {
	s.claims = append(s.claims, tab.info.ID+"/"+id)
	return s.granted, nil
}

func attentionNotificationModel(service *claimingService) (model, *bytes.Buffer) {
	m := testModel(80, 24)
	m.claimAttention = service.claim
	m.sessions[1].data = core.Snapshot{
		Workers: []core.Worker{
			{ID: "w4", Repository: "/src/site", Status: "ready"},
			{ID: "w3", Repository: "/src/site", Status: "awaiting approval", RequestIDs: []string{"r4"}},
		},
		Requests: map[string]core.Request{"r4": {Receipt: core.Receipt{WorkerID: "w3", RequestID: "r4"},
			Approvals: []core.Approval{{ID: "approval-one", State: "pending"}}}},
	}
	terminal := &bytes.Buffer{}
	m.terminal = terminal
	return m, terminal
}

// deliverAttention hands the model an attention event and delivers the
// answer to its claim.
func deliverAttention(m model, event core.WorkerAttention) model {
	next, cmd := m.Update(attentionMessage{sessionID: "b", event: event})
	return deliverSectionCloseCommands(next.(model), cmd)
}

func requireAttentionSelection(t *testing.T, m model) {
	t.Helper()
	if m.current != "b" || m.data.Workers[m.selected].ID != "w3" {
		t.Fatalf("selection = session %q worker %q, want the worker that needs the user", m.current, m.data.Workers[m.selected].ID)
	}
}

func TestGrantedClaimRaisesOneTerminalNotificationAndSelectsTheWorker(t *testing.T) {
	service := &claimingService{granted: true}
	m, terminal := attentionNotificationModel(service)

	m = deliverAttention(m, core.WorkerAttention{
		ID: "attention_one", Kind: core.AttentionApproval, WorkerID: "w3", WorkerName: "Publisher\x1b]0;evil\x07", Notify: true,
	})

	if len(service.claims) != 1 || service.claims[0] != "b/attention_one" {
		t.Fatalf("claims = %q, want one claim of the event at its service", service.claims)
	}
	// One OSC 9 sequence: Ghostty and WezTerm would show a second sequence as
	// a second notification. A semicolon cannot open another field.
	want := "\x1b]9;Publisher ]0,evil in website needs approval.\x07"
	if terminal.String() != want {
		t.Fatalf("terminal output = %q, want %q", terminal.String(), want)
	}
	requireAttentionSelection(t, m)
}

func TestRefusedClaimLeavesTheNotificationToTheService(t *testing.T) {
	// The claim came after the window: the service showed its own notice.
	service := &claimingService{granted: false}
	m, terminal := attentionNotificationModel(service)

	m = deliverAttention(m, core.WorkerAttention{
		ID: "attention_late", Kind: core.AttentionApproval, WorkerID: "w3", WorkerName: "Publisher", Notify: true,
	})

	if len(service.claims) != 1 {
		t.Fatalf("claims = %q, want one", service.claims)
	}
	if terminal.Len() != 0 {
		t.Fatalf("a refused claim reached the terminal: %q", terminal.String())
	}
	requireAttentionSelection(t, m)
}

func TestWorkerAttentionWithoutNotifySelectsTheWorkerSilently(t *testing.T) {
	service := &claimingService{granted: true}
	m, terminal := attentionNotificationModel(service)

	m = deliverAttention(m, core.WorkerAttention{
		ID: "attention_other", Kind: core.AttentionApproval, WorkerID: "w3", WorkerName: "Publisher",
	})

	if len(service.claims) != 0 || terminal.Len() != 0 {
		t.Fatalf("a notice the service shows itself was claimed %q or reached the terminal %q", service.claims, terminal.String())
	}
	requireAttentionSelection(t, m)
}

func TestWorkerAttentionKeepsTheSelectionWhileTheUserTypes(t *testing.T) {
	m, terminal := attentionNotificationModel(&claimingService{granted: true})
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Half a message")})
	m = next.(model)

	m = deliverAttention(m, core.WorkerAttention{
		ID: "attention_one", Kind: core.AttentionQuestion, WorkerID: "w3", WorkerName: "Publisher", OwnerLabel: "Release", Notify: true,
	})

	if want := "Publisher in Release has a question."; !bytes.Contains(terminal.Bytes(), []byte(want)) {
		t.Fatalf("terminal output = %q, want a notification %q", terminal.String(), want)
	}
	if m.current != "a" || m.data.Workers[m.selected].ID != "w1" {
		t.Fatalf("the notification moved the selection away from the draft: session %q worker %q", m.current, m.data.Workers[m.selected].ID)
	}
	find(t, m, "Half a message")
}

func TestWorkerAttentionLeavesTheCheckAndPreservesTheQuestionDraft(t *testing.T) {
	m := decisionFixture(t.Context())
	m.width, m.height = 100, 30
	m = shortcut(m, tea.KeyF4)
	m = typeText(m, "Partial answer")
	m = shortcut(m, tea.KeyLeft)
	cursor := m.question.draft.cursor
	m = shortcut(m, tea.KeyF6)
	m = deliver(m, attentionMessage{sessionID: m.current, event: core.WorkerAttention{
		Kind: core.AttentionApproval, WorkerID: "worker_2", WorkerName: "Approval",
	}})
	if m.decisionInspecting() || m.question != nil || m.currentListSelection().id != "worker_2" {
		t.Fatal("the notification left inspection open or failed to select its worker")
	}
	m = typeText(m, "late answer text")
	if len(m.drafts["worker_2"].text) != 0 {
		t.Fatal("answer text entered the notified worker's composer")
	}
	m = shortcut(m, tea.KeyF3)
	if m.question == nil || m.question.workerID != "worker_1" ||
		string(m.question.draft.text) != "Partial answer" || m.question.draft.cursor != cursor {
		t.Fatal("F3 did not restore the question and its draft")
	}
}

func TestTerminalsThatShowClickableNotifications(t *testing.T) {
	for _, test := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"iTerm2", map[string]string{"TERM_PROGRAM": "iTerm.app"}, true},
		{"Ghostty", map[string]string{"TERM_PROGRAM": "ghostty"}, true},
		{"WezTerm", map[string]string{"TERM_PROGRAM": "WezTerm"}, true},
		{"kitty", map[string]string{"TERM": "xterm-kitty"}, true},
		{"kitty window", map[string]string{"KITTY_WINDOW_ID": "1"}, true},
		{"Claude desktop", map[string]string{"TERM_PROGRAM": "claude-desktop"}, false},
		{"Terminal", map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, false},
		{"unknown", map[string]string{"TERM_PROGRAM": "vscode"}, false},
		{"nothing", map[string]string{}, false},
		{"tmux in iTerm2", map[string]string{"TERM_PROGRAM": "iTerm.app", "TMUX": "/tmp/tmux-501/default,1,0"}, false},
		{"tmux", map[string]string{"TERM_PROGRAM": "tmux", "TMUX": "/tmp/tmux-501/default,1,0"}, false},
		{"screen in Ghostty", map[string]string{"TERM_PROGRAM": "ghostty", "STY": "1.ttys001.host"}, false},
		{"screen in kitty", map[string]string{"TERM": "xterm-kitty", "STY": "1.ttys001.host"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := terminalShowsNotifications(func(key string) string { return test.env[key] }); got != test.want {
				t.Fatalf("terminalShowsNotifications = %v, want %v", got, test.want)
			}
		})
	}
}

type recordedConnection struct {
	stateDir string
	claim    bool
	hostApp  string
}

type connectionRecorder struct {
	mu          sync.Mutex
	connections []recordedConnection
}

func (r *connectionRecorder) connect(ctx context.Context, tab sessionTab, claim bool, hostApp string, _ func(core.WorkerAttention)) error {
	r.mu.Lock()
	r.connections = append(r.connections, recordedConnection{stateDir: tab.info.StateDir, claim: claim, hostApp: hostApp})
	r.mu.Unlock()
	<-ctx.Done()
	return ctx.Err()
}

func (r *connectionRecorder) waitFor(t *testing.T, count int) []recordedConnection {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		connections := append([]recordedConnection(nil), r.connections...)
		r.mu.Unlock()
		if len(connections) >= count {
			return connections
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("want %d attention connections", count)
	return nil
}

func TestAttentionWatchSurvivesNewClientsForTheSameService(t *testing.T) {
	recorder := &connectionRecorder{}
	watches := newAttentionWatches(true)
	watches.connect = recorder.connect
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	info := local.SessionInfo{ID: "shared", StateDir: "/state/one"}
	// Discovery builds a new client for every service on every tick.
	for range 5 {
		watches.update(ctx, []sessionTab{{info: info, client: local.UserClientFor(info)}})
	}
	if connections := recorder.waitFor(t, 1); len(connections) != 1 || !connections[0].claim {
		t.Fatalf("connections = %+v, want one claiming connection", connections)
	}
	time.Sleep(20 * time.Millisecond)
	if connections := recorder.waitFor(t, 1); len(connections) != 1 {
		t.Fatalf("new clients for the same service reopened the stream: %+v", connections)
	}

	moved := local.SessionInfo{ID: "shared", StateDir: "/state/two"}
	watches.update(ctx, []sessionTab{{info: moved, client: local.UserClientFor(moved)}})
	if connections := recorder.waitFor(t, 2); connections[1].stateDir != "/state/two" {
		t.Fatalf("a service in another state directory kept the old stream: %+v", connections)
	}
}

func TestAttentionWatchHandsTheHostAppToTheService(t *testing.T) {
	recorder := &connectionRecorder{}
	watches := newAttentionWatches(false)
	watches.connect = recorder.connect
	watches.hostApp = func() string { return "com.anthropic.claudefordesktop" }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	info := local.SessionInfo{ID: "shared", StateDir: "/state/one"}
	watches.update(ctx, []sessionTab{{info: info, client: local.UserClientFor(info)}})

	if connections := recorder.waitFor(t, 1); connections[0].hostApp != "com.anthropic.claudefordesktop" {
		t.Fatalf("connection = %+v, want the Claude desktop app as host", connections[0])
	}
}
