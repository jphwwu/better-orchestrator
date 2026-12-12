package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestClaudeSubagentAppearsBelowWorkersAndIsReadOnly(t *testing.T) {
	useClaudeHookState(t)
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore", nil)
	native, err := local.ClaudeSubagentSessionsAt(time.Now(), 0)
	if err != nil || len(native) != 1 {
		t.Fatalf("read scripted log: %v, %v", native, err)
	}

	for _, width := range []int{120, 60} {
		m := testModel(width, 30)
		m.current = native[0].ID
		m.data.Workers = m.data.Workers[:1]
		m.sessions = withClaudeSubagents([]sessionTab{{info: local.SessionInfo{ID: m.current, Label: "MCP session"}}}, native, time.Now(), 0)
		m.data.Requests["r1"] = core.Request{Approvals: []core.Approval{{ID: "pending", State: "pending"}}}
		if len(m.sessions) != 1 {
			t.Fatalf("matching service and subagents split into %d tabs", len(m.sessions))
		}

		_, workerY := find(t, m, "api")
		_, headingY := find(t, m, "Claude subagents")
		x, rowY := find(t, m, "Explore")
		if workerY >= headingY || headingY >= rowY {
			t.Fatalf("sidebar order is worker=%d, heading=%d, subagent=%d", workerY, headingY, rowY)
		}

		m = click(m, x, rowY)
		find(t, m, "Agent ID · same-agent")
		for _, action := range []string{"close-worker", "cancel", "review", "oldest", "cleanup", "changes", "model-picker", "rename", "send"} {
			if slices.ContainsFunc(m.footerButtons(), func(button button) bool { return button.action == action }) {
				t.Errorf("native selection offers %s", action)
			}

			next, cmd := m.trigger(action)
			got := next.(model)
			if cmd != nil || got.closeConfirmation != nil || got.cleanup != nil || got.review != nil ||
				got.changes != nil || got.rename != nil || got.modelPicker != nil {
				t.Fatalf("native selection performed %s", action)
			}
		}

		next, cmd := m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("example")})
		if cmd != nil || len(next.(model).drafts) != 0 {
			t.Fatal("typing on the subagent row edited a worker draft")
		}
		next, _ = m.key(tea.KeyMsg{Type: tea.KeyUp})
		if !next.(model).hasSelectedWorker() {
			t.Fatal("Up did not return to the worker")
		}
	}
}

func TestClaudeSubagentSelectionUsesTheRowKindAndID(t *testing.T) {
	m := testModel(80, 20)
	m.sessions[0].data = m.data
	for index := range 40 {
		id := fmt.Sprintf("agent-%d", index)
		m.sessions[0].subagents = append(m.sessions[0].subagents, local.ClaudeSubagent{ID: id, Type: id})
	}
	m.sessions[0].subagents = append(m.sessions[0].subagents, local.ClaudeSubagent{ID: "w1", Type: "Selected native"})
	m.selectClaudeSubagent("w1")

	for _, entry := range m.workerListEntries(m.geometry()) {
		if entry.selected && (entry.selection.kind != subagentRow || entry.index != 40) {
			t.Fatalf("the wrong list row was selected: %+v", entry)
		}
	}
	find(t, m, "▌ Selected native")

	m = shortcut(m, tea.KeyTab)
	m = shortcut(m, tea.KeyTab)
	find(t, m, "▌ Selected native")
	m = shortcut(m, tea.KeyUp)
	find(t, m, "▌ agent-39")
}

func TestNativeOnlyClaudeSessionsInTheSameCheckoutStaySeparate(t *testing.T) {
	useClaudeHookState(t)
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore Alpha", nil)
	writeClaudeEvent(t, "claude-b", "SubagentStart", "Explore Beta", nil)

	m := testModel(120, 30)
	m = discoverClaudeTabs(t, m)
	if len(m.sessions) != 2 || m.sessions[0].info.ID == m.sessions[1].info.ID {
		t.Fatalf("want two distinct tabs, got %+v", m.sessions)
	}
	for _, tab := range m.sessions {
		if tab.client != nil || !strings.HasPrefix(tab.info.Label, "Claude · checkout") || len(tab.subagents) != 1 {
			t.Fatalf("unexpected native-only tab: %+v", tab)
		}
	}

	agent, ok := m.selectedClaudeSubagent()
	if !ok {
		t.Fatal("native-only tab did not select its first subagent")
	}
	find(t, m, "Type · "+agent.Type)
	next, _ := m.key(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(model)
	other, ok := m.selectedClaudeSubagent()
	if !ok || agent.ID != other.ID || agent.Type == other.Type {
		t.Fatalf("subagents crossed sessions: first %+v, second %+v", agent, other)
	}
	find(t, m, "Type · "+other.Type)
	if rendered := strings.Join(screen(m), "\n"); strings.Contains(rendered, agent.Type) {
		t.Fatalf("screen contains the other session's agent:\n%s", rendered)
	}

	next, _ = m.key(tea.KeyMsg{Type: tea.KeyF3})
	if next.(model).attentionNotice != "No items need attention" {
		t.Fatal("Attention included native subagents")
	}
}

func TestClaudeSubagentFinishesAndResumesInTheSameRow(t *testing.T) {
	useClaudeHookState(t)
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore", nil)
	m := discoverClaudeTabs(t, testModel(120, 30))
	x, y := find(t, m, "Explore")
	m = click(m, x, y)
	find(t, m, "running")
	find(t, m, "Started ·")

	stopDetails := map[string]any{
		"background_tasks":       []map[string]string{{"id": "same-agent", "description": "List files", "status": "running"}},
		"last_assistant_message": "I found five files.",
		"agent_transcript_path":  "/claude/agent-same-agent.jsonl",
	}
	writeClaudeEvent(t, "claude-a", "SubagentStop", "Explore", stopDetails)
	m = discoverClaudeTabs(t, m)
	find(t, m, "finished")
	find(t, m, "Explore · List files")
	find(t, m, "Finished ·")
	find(t, m, "I found five files.")
	find(t, m, "/claude/agent-same-agent.jsonl")

	stopDetails["last_assistant_message"] = "Checked the list again."
	writeClaudeEvent(t, "claude-a", "SubagentStop", "Explore", stopDetails)
	m = discoverClaudeTabs(t, m)
	find(t, m, "Checked the list again.")
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore", nil)
	m = discoverClaudeTabs(t, m)
	find(t, m, "running")
	find(t, m, "Explore · List files")
	agent, _ := m.selectedClaudeSubagent()
	if m.selectedNative != "same-agent" || len(m.claudeSubagents()) != 1 || !agent.FinishedAt.IsZero() {
		t.Fatalf("resume replaced the selection or lost the running state: %+v", agent)
	}
}

func TestServiceTabKeepsSubagentsFromAnOlderLog(t *testing.T) {
	now := time.Now()
	old := local.ClaudeSubagentSession{ID: "old", LastEvent: now.Add(-48 * time.Hour),
		Subagents: []local.ClaudeSubagent{{ID: "agent"}}}

	live := []sessionTab{{info: local.SessionInfo{ID: old.ID}, client: &local.Client{}}}
	tabs := withClaudeSubagents(live, []local.ClaudeSubagentSession{old}, now, nativeSessionLifetime)
	if len(tabs) != 1 || len(tabs[0].subagents) != 1 {
		t.Fatalf("running session lost subagents from an older log: %+v", tabs)
	}
}

func TestClaudeTabsLeaveADayAfterTheirLastEventWhenAutoCloseIsOff(t *testing.T) {
	now := time.Now()
	finished := local.ClaudeSubagent{ID: "finished", StartedAt: now.Add(-50 * time.Hour), FinishedAt: now.Add(-49 * time.Hour)}
	sessions := []local.ClaudeSubagentSession{
		{ID: "yesterday", Directory: "/src/yesterday", LastEvent: now.Add(-25 * time.Hour), Subagents: []local.ClaudeSubagent{finished}},
		{ID: "today", Directory: "/src/today", LastEvent: now.Add(-time.Hour), Subagents: []local.ClaudeSubagent{finished}},
		{ID: "abandoned", Directory: "/src/abandoned", LastEvent: now.Add(-72 * time.Hour),
			Subagents: []local.ClaudeSubagent{{ID: "lost", StartedAt: now.Add(-72 * time.Hour)}}},
	}

	var ids []string
	for _, tab := range withClaudeSubagents(nil, slices.Clone(sessions), now, nativeSessionLifetime) {
		ids = append(ids, tab.info.ID)
	}
	if want := []string{"today"}; !slices.Equal(ids, want) {
		t.Fatalf("with auto-close off tabs = %q, want %q", ids, want)
	}

	// With auto-close on, the hook logs already applied the delay.
	if tabs := withClaudeSubagents(nil, slices.Clone(sessions), now, 0); len(tabs) != 3 {
		t.Fatalf("without a lifetime every session keeps its tab: %+v", tabs)
	}
}

func TestNativeClaudeTabIsNamedAfterItsConversation(t *testing.T) {
	useClaudeHookState(t)
	transcript := filepath.Join(t.TempDir(), "conversation.jsonl")
	lines := `{"type":"custom-title","customTitle":"Old name"}` + "\n" +
		`{"type":"custom-title","customTitle":"App-Weiterentwicklung überdenken"}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore", map[string]any{"transcript_path": transcript})
	writeClaudeEvent(t, "claude-b", "SubagentStart", "Explore", nil)

	m := discoverClaudeTabs(t, testModel(120, 30))
	var labels []string
	for _, tab := range m.sessions {
		labels = append(labels, tab.info.Label)
	}
	slices.Sort(labels)
	if want := []string{"Claude · App-Weiterentwicklung überdenken", "Claude · checkout"}; !slices.Equal(labels, want) {
		t.Fatalf("labels = %q, want %q", labels, want)
	}
}

func TestAutoCloseDelayHidesOldClaudeTabsInTheModel(t *testing.T) {
	useClaudeHookState(t)
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore", nil)
	writeClaudeEvent(t, "claude-a", "SubagentStop", "Explore", nil)
	ageClaudeLogs(t, 3*time.Hour)

	for _, test := range []struct {
		name     string
		settings *local.TUISettings
		tabs     int
	}{
		{"no saved preference keeps the default of a day", nil, 1},
		{"one hour hides it", &local.TUISettings{AutoClose: local.AutoCloseHour}, 0},
		{"off keeps it", &local.TUISettings{AutoClose: local.AutoCloseOff}, 1},
	} {
		m := testModel(120, 30)
		m.settings = test.settings
		if m = discoverClaudeTabs(t, m); len(m.sessions) != test.tabs {
			t.Errorf("%s: %d tabs: %+v", test.name, len(m.sessions), m.sessions)
		}
	}
}

// ageClaudeLogs moves every event of the hook logs and the logs themselves into the past.
func ageClaudeLogs(t *testing.T, age time.Duration) {
	t.Helper()
	directory := filepath.Join(os.Getenv("BETTER_ORCHESTRATOR_STATE_DIR"), "native", "claude")
	paths, err := filepath.Glob(filepath.Join(directory, "*.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no hook logs: %v", err)
	}

	past := time.Now().Add(-age)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		var aged []byte
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
			var event map[string]any
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}

			event["time"] = past.UTC().Format(time.RFC3339Nano)
			encoded, _ := json.Marshal(event)
			aged = append(append(aged, encoded...), '\n')
		}
		if err := os.WriteFile(path, aged, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
	}
}

func useClaudeHookState(t *testing.T) {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", filepath.Join(t.TempDir(), "state"))
}

func writeClaudeEvent(t *testing.T, sessionID, event, agentType string, details map[string]any) {
	t.Helper()
	payload := map[string]any{
		"session_id": sessionID, "hook_event_name": event, "agent_id": "same-agent",
		"agent_type": agentType, "cwd": "/path/to/checkout",
	}
	for name, value := range details {
		payload[name] = value
	}

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.RecordClaudeHook(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
}

func discoverClaudeTabs(t *testing.T, m model) model {
	t.Helper()
	message := m.discover().(discoveryMessage)
	if message.err != nil {
		t.Fatal(message.err)
	}

	updated, _ := m.Update(message)
	return updated.(model)
}

func TestNativeClaudeTabsFromTheSameCheckoutHaveDistinctLabels(t *testing.T) {
	useClaudeHookState(t)
	writeClaudeEvent(t, "claude-a", "SubagentStart", "Explore Alpha", nil)
	writeClaudeEvent(t, "claude-b", "SubagentStart", "Explore Beta", nil)

	m := discoverClaudeTabs(t, testModel(120, 30))
	if len(m.sessions) != 2 || m.sessions[0].info.Label == m.sessions[1].info.Label {
		t.Fatalf("labels are not distinct: %+v", m.sessions)
	}
	for _, want := range []string{"claude-a", "claude-b"} {
		if !slices.ContainsFunc(m.sessions, func(tab sessionTab) bool { return strings.Contains(tab.info.Label, want) }) {
			t.Errorf("no label shows the Claude session ID %q: %+v", want, m.sessions)
		}
	}
}

func TestStaleRunningSubagentShowsUnknown(t *testing.T) {
	now := time.Now()
	s := testModel(120, 30).theme()
	stale := local.ClaudeSubagent{ID: "a", Type: "Explore", StartedAt: now.Add(-3 * time.Hour), LastEventAt: now.Add(-3 * time.Hour)}
	if got := s.claudeSubagentStatus(stale); !strings.Contains(got, "unknown") || strings.Contains(got, "running") {
		t.Fatalf("stale subagent status = %q", got)
	}

	fresh := local.ClaudeSubagent{ID: "b", StartedAt: now.Add(-3 * time.Hour), LastEventAt: now.Add(-time.Minute)}
	if got := s.claudeSubagentStatus(fresh); !strings.Contains(got, "running") {
		t.Fatalf("fresh subagent status = %q", got)
	}
}

func TestNeedsReadingFilterHidesALostSubagent(t *testing.T) {
	m := testModel(120, 30)
	m.inboxNeedsReading = true
	running := local.ClaudeSubagent{ID: "running"}
	lost := local.ClaudeSubagent{ID: "lost", Lost: true}
	if !m.inboxKeepsAgent(running) || m.inboxKeepsAgent(lost) {
		t.Fatal("the filter must keep the running subagent and hide the lost one")
	}
}
