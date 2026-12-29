package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

// Deliberately reuse complete worker and request IDs on each service.
func conversationTab(id, title, source, prefix string) sessionTab {
	info := local.SessionInfo{ID: id, Label: title, IDSource: source, Shared: id == local.SharedSessionID}
	tab := sessionTab{info: info, client: &local.Client{}, workers: 2}
	tab.data.Requests = make(map[string]core.Request)
	for i := 1; i <= 2; i++ {
		worker, request := fmt.Sprintf("worker-%d", i), fmt.Sprintf("request-%d", i)
		name := fmt.Sprintf("%s%d", prefix, i)
		w := core.Worker{ID: worker, Status: "working", Repository: "/project", Role: "read-only",
			Runtime: core.RuntimeOpenCode, WorkerIdentity: core.WorkerIdentity{Name: name}, LatestRequestID: request, RequestIDs: []string{request}}
		if tab.info.Shared {
			w.WorkerOwner = core.WorkerOwner{OwnerID: "abcdefgh-owner", OwnerLabel: title, OwnerSource: source}
		}
		tab.data.Workers = append(tab.data.Workers, w)
		tab.data.Requests[request] = core.Request{Receipt: core.Receipt{WorkerID: worker, RequestID: request}, Sender: core.Coordinator, Task: "Task for " + name, Status: "working"}
	}
	return tab
}

func conversationTabs() []sessionTab {
	return []sessionTab{
		conversationTab(local.SharedSessionID, "Better Golf", "claude-session", "Golf"),
		conversationTab("abcdefgh-planner", "Better Planner", "codex-thread", "Plan"),
		conversationTab("abcdefgh-tools", "Better Orchestrator", "claude-session", "Tools"),
	}
}

func TestConversationListAcrossServices(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			tabs := conversationTabs()
			m := newTerminalModel(t.Context())
			m.width, m.height = size[0], size[1]
			m = deliver(m, discoveryMessage{sessions: tabs})
			fitsTheTerminal(t, m)
			list := func() string {
				g := m.geometry()
				return ansi.Strip(strings.Join(m.workerList(g.workers.w-4, g), "\n"))
			}
			text := list()
			for _, name := range []string{"Golf1", "Golf2", "Plan1", "Plan2", "Tools1", "Tools2"} {
				if strings.Count(text, name) != 1 {
					t.Fatalf("expected one %s in %s", name, text)
				}
			}
			entries := m.workerListEntries(m.geometry())
			selected := 0
			for _, entry := range entries {
				if entry.selected {
					selected++
				}
				if entry.selection.kind == workerRow && entry.rows != 2 {
					t.Fatalf("expected a two-line agent, got %d lines", entry.rows)
				}
			}
			if strings.Count(text, "Claude") != 2 || strings.Count(text, "Codex") != 1 || selected != 1 || len(entries) != 9 {
				t.Fatalf("wrong sources, selection or row count:\n%s", text)
			}
			x, y := find(t, m, "Plan2")
			m = click(m, x, y+1)
			if m.client != tabs[1].client || m.current != tabs[1].info.ID || m.selected != 1 || len(m.data.Requests) != 2 {
				t.Fatal("the second row did not select the private worker")
			}
			find(t, m, "Task for Plan2")
			assertAbsent(t, m, "Task for Golf2")
			m = shortcut(m, tea.KeyDown)
			if m.current != tabs[2].info.ID || m.selected != 0 {
				t.Fatal("Down did not cross the service boundary")
			}
			m = shortcut(m, tea.KeyUp)
			if m.focusedSection == nil || m.hasSelectedWorker() {
				t.Fatal("Up did not focus the private session heading")
			}
			m = shortcut(m, tea.KeyLeft)
			folded := *m.focusedSection
			if strings.Contains(list(), "Tools1") || !m.foldedSections[folded] {
				t.Fatalf("fold lost: %s", list())
			}
			m = shortcut(m, tea.KeyUp)
			if m.current != tabs[1].info.ID || m.selected != 1 {
				t.Fatal("Up from a folded section picked a different worker")
			}
			m = shortcut(m, tea.KeyF1)
			if m.closeConfirmation == nil || m.closeConfirmation.client != tabs[1].client || m.closeConfirmation.workerID != "worker-2" {
				t.Fatal("close confirmation targets another service")
			}
			m = shortcut(m, tea.KeyEsc)
			m = deliver(m, snapshotMessage{sessionID: tabs[0].info.ID, client: tabs[0].client, data: tabs[0].data})
			find(t, m, "Task for Plan2")
			tabs = slices.Clone(tabs)
			tabs[2].info.Label = "Renamed"
			m = deliver(m, discoveryMessage{sessions: tabs})
			if !strings.Contains(list(), "▸ Renamed") || !m.foldedSections[folded] {
				t.Fatalf("rename lost folded identity: %s", list())
			}
			m.applySettings(local.TUISettings{WorkerGrouping: local.GroupFlat}, nil)
			if strings.Contains(list(), "Golf1") {
				t.Fatal("flat view included another service")
			}
			m.applySettings(local.TUISettings{WorkerGrouping: local.GroupByConversation}, nil)
			if !strings.Contains(list(), "Golf1") || !strings.Contains(list(), "▸ Renamed") {
				t.Fatalf("F2 return lost grouping: %s", list())
			}
		})
	}
}

func TestConversationListDistinguishesOwnersAndNativeAgents(t *testing.T) {
	tabs := conversationTabs()
	shared := &tabs[0]
	other := shared.data.Workers[1]
	other.OwnerID = "abcdefgh-other"
	shared.data.Workers[1] = other
	shared.data.Workers = append(shared.data.Workers, core.Worker{ID: "cli", WorkerIdentity: core.WorkerIdentity{Name: "Unassigned"}, Status: "ready"})
	for _, worker := range shared.data.Workers[:2] {
		shared.subagents = append(shared.subagents, local.ClaudeSubagent{ID: "same", ConversationID: worker.OwnerID, Conversation: "Better Golf", Type: "Explore", LastMessage: worker.OwnerID})
	}
	tabs[1].info.Label = "Better Golf"
	tabs[2].info.Label = "Better Golf"
	m := newTerminalModel(t.Context())
	m.width, m.height = 120, 45
	m = deliver(m, discoveryMessage{sessions: tabs})
	seen := map[string]bool{}
	var native []workerListItem
	var owner string
	for _, item := range m.workerListItems() {
		switch item.selection.kind {
		case sectionRow:
			owner = item.section.key.value
			label := item.section.conversationHeading(22)
			if seen[label] {
				t.Fatalf("ambiguous title %q", label)
			}
			seen[label] = true
		case subagentRow:
			if owner == "" || owner != item.selection.conversationID {
				t.Fatal("hook agent attached by title or directory")
			}
			native = append(native, item)
		}
	}
	if len(seen) != 5 || !seen["No conversation"] || len(native) != 2 {
		t.Fatalf("groups %v, native rows %d", seen, len(native))
	}
	m.selectListItem(native[1])
	agent, ok := m.selectedClaudeSubagent()
	if !ok || agent.LastMessage != native[1].selection.conversationID || m.hasSelectedWorker() {
		t.Fatal("same agent ID opened the other conversation")
	}
	for _, action := range []string{"close-worker", "close-failed", "close-finished", "cancel", "send", "rename", "review"} {
		next, cmd := m.trigger(action)
		if cmd != nil || next.(model).closeConfirmation != nil {
			t.Fatalf("native agent allowed %s", action)
		}
	}
	tabs = slices.Clone(tabs)
	tabs[0].subagents = slices.DeleteFunc(slices.Clone(tabs[0].subagents), func(a local.ClaudeSubagent) bool { return a.ConversationID == agent.ConversationID })
	m = deliver(m, discoveryMessage{sessions: tabs})
	if _, ok := m.selectedClaudeSubagent(); ok || m.hasSelectedWorker() {
		t.Fatal("the missing agent was silently replaced")
	}
}

func TestConversationListKeepsExplicitFilters(t *testing.T) {
	m := scopedModel(t)
	m.allTabs[0].info.Shared = true
	m.allTabs[1].data.Workers = append(m.allTabs[1].data.Workers, core.Worker{ID: "private", Repository: m.allTabs[0].data.Workers[0].Repository, Status: "ready"})
	m = discoverScoped(t, m)
	ids := func() []string {
		var rows []string
		for _, item := range m.workerListItems() {
			if item.selection.kind == workerRow {
				rows = append(rows, item.selection.id)
			}
		}
		return rows
	}
	if !slices.Equal(ids(), []string{"wa", "wl", "private"}) {
		t.Fatalf("scoped rows %v", ids())
	}
	m = shortcut(m, tea.KeyF12)
	if len(ids()) != 5 {
		t.Fatalf("F12 rows %v", ids())
	}
	m.requested = "other"
	m.switchSession("other")
	find(t, m, "Tab only · other")
	if len(ids()) != 2 || slices.Contains(ids(), "wa") {
		t.Fatalf("session rows %v", ids())
	}
	m = deliver(m, discoveryMessage{sessions: m.allTabs[:1]})
	if m.hasSelectedWorker() || m.current != "" {
		t.Fatal("a missing requested session fell through to another service")
	}
	find(t, m, "Waiting for session other")
}

// Serve only a scripted snapshot and liveness response. Any write, history
// subscription or delivery acknowledgment reaches the unexpected counter.
type conversationProbe struct {
	summaries, details, unexpected atomic.Int32
	legacyData                     atomic.Pointer[core.Snapshot]
}

func serveConversationProbe(t *testing.T, root string, tab sessionTab, legacy bool) *conversationProbe {
	t.Helper()
	dir := root
	if !tab.info.Shared {
		dir = filepath.Join(root, core.SessionsDirectory, tab.info.ID)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(tab.info)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "tui.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	probe := new(conversationProbe)
	probe.legacyData.Store(&tab.data)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if legacy && r.Method == http.MethodGet && r.URL.Path == "/workers" {
			_ = json.NewEncoder(w).Encode(core.WorkerList{Workers: probe.legacyData.Load().Workers})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/service" {
			_ = json.NewEncoder(w).Encode(local.ServiceIdentity{PID: 1})
			return
		}
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/snapshot" || query.Get("view") != "2" {
			probe.unexpected.Add(1)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		worker := query.Get("worker")
		if worker != "" {
			probe.details.Add(1)
		} else {
			probe.summaries.Add(1)
		}
		if legacy {
			_ = json.NewEncoder(w).Encode(probe.legacyData.Load())
			return
		}
		if query.Get("since") != "" && worker == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ids := []string{}
		delta := core.TUISnapshotDelta{Revision: "probe.1", Reset: query.Get("since") == "", WorkerIDs: &ids,
			Workers: map[string]core.Worker{}, Requests: map[string]core.Request{}, Details: map[string]core.TUIDetails{}}
		for _, agent := range tab.data.Workers {
			ids = append(ids, agent.ID)
			delta.Workers[agent.ID] = agent
			id := agent.LatestRequestID
			request := tab.data.Requests[id]
			if agent.ID == worker {
				delta.Details[id] = core.TUIDetails{Request: request}
			}
			request.Task = ""
			delta.Requests[id] = request
		}
		_ = json.NewEncoder(w).Encode(delta)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return probe
}

func TestLegacyDiscoverySeesANewWorkerAndItsPendingApproval(t *testing.T) {
	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	tabs := conversationTabs()
	serveConversationProbe(t, root, tabs[0], false)
	initial := tabs[1]
	initial.data = core.Snapshot{Workers: []core.Worker{}}
	probe := serveConversationProbe(t, root, initial, true)
	m := newTerminalModel(t.Context())
	refresh := func() {
		t.Helper()
		next, _ := m.update(m.discover())
		m = next.(model)
		if m.discoverIncomplete || m.current != local.SharedSessionID {
			t.Fatal("lost the active service")
		}
	}
	refresh()
	probe.legacyData.Store(&tabs[1].data)
	refresh()
	find(t, m, "Plan1")
	if !m.workerOverview().partial {
		t.Fatal("inactive legacy view gave a complete overview")
	}
	changed := tabs[1].data
	changed.Workers = slices.Clone(changed.Workers)
	changed.Workers[0].Status = "awaiting approval"
	changed.Requests = map[string]core.Request{"request-1": {Status: "working", Approvals: []core.Approval{{ID: "approval", State: "pending"}}}}
	probe.legacyData.Store(&changed)
	refresh()
	refresh()
	if got := m.workerOverview().personal; got != 1 {
		t.Fatalf("personal decisions: %d", got)
	}
	if got := probe.summaries.Load(); got != 3 {
		t.Fatalf("full snapshots: %d, want initial and two transitions", got)
	}
}

func TestConversationDiscoveryUsesSummariesForTwoReaders(t *testing.T) {
	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	tabs := conversationTabs()
	probes := make([]*conversationProbe, 0, len(tabs))
	for i, tab := range tabs {
		probes = append(probes, serveConversationProbe(t, root, tab, i == 2))
	}
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		m := newTerminalModel(t.Context())
		m.width, m.height = size[0], size[1]
		for range 2 {
			discovery := m.discover().(discoveryMessage)
			if discovery.err != nil || discovery.incomplete || len(discovery.sessions) != 3 {
				t.Fatalf("incomplete discovery: %v, %d tabs", discovery.err, len(discovery.sessions))
			}
			m.allTabs = discovery.sessions
			m.updateSessions(m.allTabs)
			m.discovered = true
			find(t, m, "(cached)")
			if len(m.workerListEntries(m.geometry())) != 9 {
				t.Fatalf("missing rows:\n%s", m.View())
			}
			assertAbsent(t, m, "Task for Tools1", "Task for Plan1")
		}
		// Select the inactive service and load exactly its second worker.
		x, y := find(t, m, "Plan2")
		result, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if cmd == nil {
			t.Fatal("selection did not request details")
		}
		m = deliver(result.(model), cmd())
		find(t, m, "Task for Plan2")
		assertAbsent(t, m, "Task for Golf2", "Task for Tools2")
		if len(m.readResults) != 0 {
			t.Fatal("display marked a result read")
		}
	}
	for index, probe := range probes {
		want := int32(4)
		if index == 2 {
			want = 2
		}
		if probe.summaries.Load() != want || probe.unexpected.Load() != 0 || probe.details.Load() != []int32{0, 2, 0}[index] {
			t.Fatalf("service %d: summaries %d, details %d, unexpected %d", index, probe.summaries.Load(), probe.details.Load(), probe.unexpected.Load())
		}
	}
}

func TestConversationDiscoveryRejectsReplacedService(t *testing.T) {
	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	tab := conversationTabs()[0]
	serveConversationProbe(t, root, tab, false)
	m := newTerminalModel(t.Context())
	m = deliver(m, m.discover())
	if !m.hasSelectedWorker() || m.client == nil {
		t.Fatal("missing initial service")
	}
	oldClient := m.client
	row := m.workerListItems()[1]
	m.toggleSelectedSection()
	key := *m.focusedSection
	m = shortcut(m, tea.KeyF1)
	if m.closeConfirmation == nil {
		t.Fatal("no confirmation for the old service")
	}
	if err := os.Rename(filepath.Join(root, "tui.sock"), filepath.Join(root, "previous.sock")); err != nil {
		t.Fatal(err)
	}
	replacement := serveConversationProbe(t, root, conversationTab(local.SharedSessionID, "Replacement", "codex-thread", "Fresh"), false)
	if err := oldClient.MarkResultRead(t.Context(), "request-1"); err == nil || replacement.unexpected.Load() != 0 {
		t.Fatal("old client wrote to the new socket")
	}
	m = deliver(m, m.discover())
	m = deliver(m, snapshotMessage{sessionID: m.current, client: oldClient, data: tab.data})
	m.selectListItem(row)
	if m.client == oldClient || m.hasSelectedWorker() || m.closeConfirmation != nil || m.foldedSections[key] {
		t.Fatal("a replaced service inherited an action, selection or fold")
	}
	find(t, m, "Fresh1")
	assertAbsent(t, m, "Golf1")
	m = shortcut(m, tea.KeyDown)
	if !m.hasSelectedWorker() || m.data.Workers[m.selected].Name != "Fresh1" {
		t.Fatal("the replacement cannot be selected explicitly")
	}
}

func TestConversationReconnectRequiresExplicitSelection(t *testing.T) {
	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	tab := conversationTabs()[0]
	original := tab
	original.data.Workers = tab.data.Workers[:1]
	serveConversationProbe(t, root, original, false)
	m := newTerminalModel(t.Context())
	// Drive discovery separately from the live poll so we can inspect
	// the target before dispatching the next request.
	discover := func() {
		t.Helper()
		next, _ := m.update(m.discover())
		m = next.(model)
		if !m.discovered || m.discoverIncomplete || m.client == nil {
			t.Fatal("expected a reachable service")
		}
	}
	discover()
	if !m.hasSelectedWorker() {
		t.Fatal("initial discovery did not select the worker")
	}
	const draftText = "Only for Golf1"
	for _, worker := range tab.data.Workers {
		// Even a service with the same worker ID must not inherit the draft.
		m = typeText(m, draftText)
		find(t, m, draftText)
		old := m.currentService()
		next, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = next.(model)
		submission := m.drafts[m.data.Workers[m.selected].ID].submission
		if submit == nil || submission == nil {
			t.Fatal("no pending submission to the original listener")
		}
		if err := os.Rename(filepath.Join(root, "tui.sock"), filepath.Join(root, worker.ID+".sock")); err != nil {
			t.Fatal(err)
		}
		m = deliver(m, m.discover())
		if saved := m.otherMessages[old.sessionID]; saved.service != old {
			t.Fatal("discovery discarded the original state before confirming replacement")
		}
		restarted := tab
		restarted.data.Workers = []core.Worker{worker}
		probe := serveConversationProbe(t, root, restarted, false)
		discover()
		if m.currentService() == old || len(m.otherMessages) != 0 {
			t.Fatal("discovery kept the replaced listener's identity or parked state")
		}
		m = deliver(m, attentionMessage{service: m.currentService(), sessionID: m.current,
			event: core.WorkerAttention{Kind: core.AttentionApproval, WorkerID: worker.ID}})
		find(t, m, "Selection cleared")
		find(t, m, "Press ↓ or click an agent")
		assertAbsent(t, m, draftText, "Task for Golf")
		if m.hasSelectedWorker() || m.refreshTarget().worker != "" || probe.details.Load() != 0 {
			t.Fatal("a replacement selected a worker without user input")
		}
		if _, send := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); send != nil {
			t.Fatal("Enter scheduled an action before reselection")
		}
		next, refresh := m.Update(tea.KeyMsg{Type: tea.KeyDown})
		if refresh == nil || next.(model).refreshTarget().worker != worker.ID {
			t.Fatal("Down did not request the selected worker's details")
		}
		m = deliver(next.(model), refresh())
		find(t, m, "Task for "+worker.Name)
		assertAbsent(t, m, "Selection cleared", draftText)
		// Late completions from the old socket must not clear a new
		// draft or cancellation with the same worker ID.
		m = typeText(m, "replacement")
		m.cancellations[worker.ID] = cancellation{}
		next, late := m.Update(submittedMessage{submission: submission, receipt: core.Receipt{WorkerID: submission.input.WorkerID, RequestID: "accepted"}})
		m = next.(model)
		if late != nil {
			t.Fatal("late submission scheduled another action")
		}
		m = deliver(m, canceledMessage{sessionID: m.current, service: old, workerID: worker.ID})
		m = deliver(m, workerClosedMessage{sessionID: m.current, service: old, workerID: worker.ID})
		if _, ok := m.cancellations[worker.ID]; !ok || string(m.drafts[worker.ID].text) != "replacement" {
			t.Fatal("late action changed the replacement session")
		}
		delete(m.cancellations, worker.ID)
		delete(m.drafts, worker.ID)
		if probe.details.Load() != 1 || probe.unexpected.Load() != 0 {
			t.Fatal("reselection should only fetch the selected conversation")
		}
	}
}

func TestConversationDiscoveryKeepsResponsiveServices(t *testing.T) {
	root := statetest.PrivateDir(t)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	tabs := conversationTabs()
	serveConversationProbe(t, root, tabs[1], false)
	path := filepath.Join(root, "tui.sock")
	stalled, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	m := newTerminalModel(t.Context())
	partial := m.discover().(discoveryMessage)
	if !partial.incomplete || len(partial.sessions) != 1 {
		t.Fatalf("wanted one healthy service, got %d", len(partial.sessions))
	}
	m = deliver(m, partial)
	find(t, m, "Plan1")
	m = shortcut(m, tea.KeyDown)
	if !m.hasSelectedWorker() || m.selected != 1 {
		t.Fatal("unanswered service stopped navigation")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.ctx = ctx
	canceled := m.discover().(discoveryMessage)
	if !canceled.incomplete || len(canceled.sessions) != 0 {
		t.Fatal("canceled discovery reused a service")
	}
}

func TestConversationListPinsHookOnlySelection(t *testing.T) {
	sessions := []local.ClaudeSubagentSession{
		{ID: "hash-alpha", ClaudeID: "abcdefgh-1", Subagents: []local.ClaudeSubagent{{ID: "agent", Conversation: "Project", ConversationID: "hash-alpha", LastMessage: "First reply"}}},
		{ID: "hash-beta", ClaudeID: "abcdefgh-2", Subagents: []local.ClaudeSubagent{{ID: "agent", Conversation: "Project", ConversationID: "hash-beta", LastMessage: "Second reply"}}},
	}
	m := newTerminalModel(t.Context())
	// A chosen private ID that happens to match a log is not a Claude link.
	tabs := withClaudeSubagents([]sessionTab{{info: local.SessionInfo{ID: "hash-alpha", IDSource: "explicit"}}}, sessions, m.now(), 0)
	if len(tabs) != 2 || len(tabs[0].subagents) > 0 || len(tabs[1].subagents) != 2 {
		t.Fatal("hook associated with an explicit private session")
	}
	agents := tabs[1].subagents
	if agents[0].Conversation == agents[1].Conversation {
		t.Fatal("identical short IDs left identical headings")
	}
	m = deliver(m, discoveryMessage{sessions: tabs})
	find(t, m, "First reply")
	tabs = slices.Clone(tabs)
	tabs[1].subagents = []local.ClaudeSubagent{agents[1], agents[0]}
	m = deliver(m, discoveryMessage{sessions: tabs})
	find(t, m, "First reply")
	assertAbsent(t, m, "Second reply")
}
