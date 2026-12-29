package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func workerActivityModel(width, height int) model {
	m := testModel(width, height)
	m.sessions = []sessionTab{{info: local.SessionInfo{ID: m.current, Label: "Shared", Shared: true}}}
	m.data = core.Snapshot{Requests: make(map[string]core.Request)}
	m.changeCounts = make(map[string]changeCount)
	now := time.Unix(1_800_000_000, 0)
	m.clock = func() time.Time { return now }
	for i, setup := range []struct {
		task, activity string
		runtime        core.Runtime
		status         string
	}{
		{"Save offline", "Writing scorecard", core.RuntimeCodex, "working"},
		{"Review tests", "Running go test", core.RuntimeCodex, "working"},
		{"Check sync", "Asked a question", core.RuntimeCopilot, "awaiting answer"},
		{"Find duplicates", "No answer from the model provider for 2 min", core.RuntimeOpenCode, "working"},
		{"Fix keys", "Reply received", core.RuntimeCodex, "ready"},
		{"Fix inbox", "Reply received", core.RuntimeCodex, "ready"},
	} {
		id := fmt.Sprintf("worker-%d", i)
		requestID := fmt.Sprintf("request-%d", i)
		w := core.Worker{ID: id, Repository: "/fixture",
			WorkerIdentity: core.WorkerIdentity{Name: id},
			WorkerOwner:    core.WorkerOwner{OwnerID: fmt.Sprintf("owner-%d", i/2)},
			Runtime:        setup.runtime, Status: setup.status, LatestActivity: setup.activity,
			RequestIDs: []string{requestID}, LatestRequestID: requestID,
			ListActivity: &core.TUIWorkerActivity{RequestID: requestID, Task: setup.task,
				ObservedAt: now.Add(-8 * time.Second), HasCoordinator: true},
		}
		r := core.Request{Receipt: core.Receipt{RequestID: requestID, WorkerID: id}, Status: "working"}
		switch i {
		case 1:
			w.Role = "writing"
			w.Worktree = &core.Worktree{Branch: "worker/test-branch"}
			m.changeCounts[id] = changeCount{known: true, untracked: 1, changed: 2}
			w.Usage = &core.WorkerUsage{VerifiedModel: "gpt-6.2-sol", EffectiveModel: "gpt-6.2-sol", EffectiveEffort: "high"}
			w.ListActivity.TestStartedAt = now.Add(-3 * time.Minute)
		case 2:
			r.Questions = []core.Question{{ID: "rounding", State: "pending", RequestedAt: now.Add(-9 * time.Second)}}
		case 3:
			w.ModelSettings = codex.ModelSettings{Model: "glm-5.3", Effort: "high"}
			w.ModelSilence = &core.ModelSilence{Seconds: 120}
		case 4:
			r.Status = "completed"
			w.RequestIDs = append([]string{"old-failure"}, w.RequestIDs...)
			m.data.Requests["old-failure"] = core.Request{Status: "failed"}
		case 5:
			r.Status, r.Check = "completed", &core.CheckRun{Status: "failed"}
		}
		m.data.Workers = append(m.data.Workers, w)
		m.data.Requests[requestID] = r
	}
	return m
}

func TestWorkerListActivityUsesSameSnapshotAtSidebarAndFullWidth(t *testing.T) {
	for _, terminal := range [][2]int{{80, 24}, {120, 32}} {
		m := workerActivityModel(terminal[0], terminal[1])
		for _, fullWidth := range []bool{false, true} {
			g := m.geometry()
			if fullWidth {
				g.workers.w = terminal[0]
			}
			width := g.workers.w - 4
			lines := m.workerList(width, g)
			for _, line := range lines {
				if lipgloss.Width(line) != width {
					t.Errorf("%d × %d, full width %t: row width = %d, want %d", terminal[0], terminal[1], fullWidth, lipgloss.Width(line), width)
				}
			}
			text := ansi.Strip(strings.Join(lines, "\n"))
			for _, want := range []string{"Save offline", "Review", "Ask coordinator", "Test running", "go test", "3m", "sol 6.2",
				"Quiet", "glm-5.3", "2 min", "Fix keys completed", "✕", "check failed"} {
				if !strings.Contains(text, want) {
					t.Errorf("%d × %d, full width %t: missing %q in\n%s", terminal[0], terminal[1], fullWidth, want, text)
				}
			}
			if !fullWidth && strings.Contains(text, "test-branch") {
				t.Errorf("branch displaced detail in the sidebar:\n%s", text)
			}
			if fullWidth {
				for _, want := range []string{"Reply received 8s ago · 1 older failure", "✓high", "test-branch", "+1 ~2"} {
					if !strings.Contains(text, want) {
						t.Errorf("wide rows lost %q:\n%s", want, text)
					}
				}
			}
		}
	}
}

func TestWorkerListActivityDistinguishesOwnershipAndRecovery(t *testing.T) {
	m := workerActivityModel(120, 32)
	w := m.data.Workers[2]
	id := w.ListActivity.RequestID
	r := m.data.Requests[id]
	for _, tc := range []struct {
		status, label, content string
		setup                  func(*core.Worker, *core.Request)
	}{
		{"awaiting answer", "Ask coordinator", "Waiting for a decision", func(*core.Worker, *core.Request) {}},
		{"awaiting answer", "Your answer", "Waiting for a decision", func(_ *core.Worker, r *core.Request) { r.Questions[0].Secret = true }},
		{"awaiting answer", "Owner unknown", "Waiting for a decision", func(w *core.Worker, r *core.Request) {
			w.ListActivity.HasCoordinator = false
			r.Questions[0].Secret = false
		}},
		{"awaiting approval", "Your approval", "Waiting for a decision", func(_ *core.Worker, r *core.Request) {
			r.Questions = nil
			r.Approvals = []core.Approval{{State: "pending", RequestedAt: m.now().Add(-4 * time.Second)}}
		}},
		{"working", "Reconnecting", "Reconnecting to the model provider", func(w *core.Worker, r *core.Request) {
			r.Approvals = nil
			w.LatestActivity = "Reconnecting to the model provider (2/5)"
		}},
		{"working", "Permission wait", "Runtime awaits permission", func(w *core.Worker, _ *core.Request) {
			w.ModelSilence = &core.ModelSilence{Seconds: 300, PendingPermission: "configured command"}
		}},
		{"working", "working", "Reading test files", func(w *core.Worker, _ *core.Request) {
			w.ModelSilence = nil
			w.LatestActivity = "Reading test files"
		}},
	} {
		w.Status = tc.status
		tc.setup(&w, &r)
		m.data.Requests[id] = r
		rows := m.groupedWorkerEntry(w, m.cardInfo(w), 76, true, "")
		if !strings.Contains(rows[0], tc.label) || !strings.Contains(rows[1], tc.content) {
			t.Errorf("%s rows = %q", tc.label, rows)
		}
	}
}

func TestWorkerOverviewCountsTheOwnerOfNativeAndManagedAgentsOnce(t *testing.T) {
	m := workerActivityModel(120, 32)
	m.sessions[0].subagents = []local.ClaudeSubagent{{
		ID: "native", ConversationID: m.data.Workers[0].OwnerID,
	}}
	if got := m.workerOverview(); got.sessions != 3 || got.agents != 7 {
		t.Fatalf("shared conversation counted twice: %+v", got)
	}
	private := conversationTab("private", "Planner", "claude-session", "Tasks")
	private.subagents = []local.ClaudeSubagent{{ID: "private-native", ConversationID: private.info.ID}}
	m.sessions = append(m.sessions, private)
	if got := m.workerOverview(); got.sessions != 4 || got.agents != 10 {
		t.Fatalf("private conversation counted twice: %+v", got)
	}
}

func TestPrivateAgentRowsPreserveTaskAndEffort(t *testing.T) {
	m := workerActivityModel(80, 24)
	m.sessions[0].info.Shared = false
	w := &m.data.Workers[0]
	w.Runtime = core.RuntimeClaudeCode
	w.ModelSettings = codex.ModelSettings{Model: "sonnet-5.6", Effort: "high"}
	g := m.geometry()
	width := g.workers.w - 4
	text := ansi.Strip(strings.Join(m.workerList(width, g), "\n"))
	for _, part := range []string{"Save offline", "5.6 H", "Review", "Fix keys"} {
		if !strings.Contains(text, part) {
			t.Fatalf("missing %q in private sidebar:\n%s", part, text)
		}
	}
}

func TestSilentNativeAgentDoesNotCountAsRunning(t *testing.T) {
	m := workerActivityModel(120, 32)
	before := m.workerOverview()
	m.sessions[0].subagents = []local.ClaudeSubagent{{ID: "quiet", ConversationID: m.data.Workers[0].OwnerID, LastEventAt: m.now().Add(-staleSubagentAfter - time.Second)}}
	if got := m.workerOverview(); !got.partial || got.active != before.active || got.agents != before.agents+1 {
		t.Fatalf("unknown native activity: %+v", got)
	}
}

func TestStandaloneWorkerHasCompleteAttentionUntilAnUnassignedQuestion(t *testing.T) {
	m := workerActivityModel(80, 24)
	w := &m.data.Workers[2]
	w.OwnerID = ""
	w.ListActivity.HasCoordinator = false
	id := w.ListActivity.RequestID
	r := m.data.Requests[id]
	if got := m.workerOverview(); !got.partial || got.unassigned != 1 {
		t.Fatalf("question without an owner: %+v", got)
	}
	w.Status = "working"
	r.Questions = nil
	m.data.Requests[id] = r
	if got := m.workerOverview(); got.partial || got.questions != 0 || got.agents != 6 || got.sessions != 3 {
		t.Fatalf("standalone worker after answering: %+v", got)
	}
	delete(m.data.Requests, id)
	if !m.workerOverview().partial {
		t.Fatal("a missing request must still mark the overview incomplete")
	}
}

func TestWorkerOverviewDoesNotGiveAllClearForPartialData(t *testing.T) {
	m := workerActivityModel(80, 24)
	want := workerOverviewCounts{sessions: 3, agents: 6, active: 3, quiet: 1, questions: 1, coordinator: 1, failedChecks: 1}
	if got := m.workerOverview(); got != want {
		t.Fatalf("complete overview = %+v, want %+v", got, want)
	}
	line := m.workerOverviewLine()
	for _, part := range []string{"3 sessions", "6 agents", "3 active", "1 quiet", "1 coord", "1 check ✕", "0 for you"} {
		if !strings.Contains(line, part) {
			t.Errorf("overview %q lacks %q", line, part)
		}
	}
	for _, lost := range []model{
		func() model { next := m; next.discoverIncomplete = true; return next }(),
		func() model { next := m; next.err = errors.New("connection lost"); return next }(),
	} {
		if line := lost.workerOverviewLine(); !strings.Contains(line, "Partial") || !strings.Contains(line, "? for you") ||
			strings.Contains(line, "0 for you") {
			t.Errorf("partial overview = %q", line)
		}
	}
	w := m.data.Workers[2]
	r := m.data.Requests[w.ListActivity.RequestID]
	r.Questions[0].Secret = true
	m.data.Requests[w.ListActivity.RequestID] = r
	if got := m.workerOverview(); got.personal != 1 || got.coordinator != 0 || got.questions != 1 {
		t.Errorf("secret question overview = %+v", got)
	}
	w.ListActivity.HasCoordinator = false
	r.Questions[0].Secret = false
	m.data.Requests[w.ListActivity.RequestID] = r
	if got := m.workerOverview(); !got.partial || got.unassigned != 1 || got.personal != 0 || got.coordinator != 0 {
		t.Errorf("unassigned question overview = %+v", got)
	}
}

func TestWorkerListModelUsesReportedAndRequestedSettingsSeparately(t *testing.T) {
	w := core.Worker{Runtime: core.RuntimeCodex, ModelSettings: codex.ModelSettings{Model: "gpt-6.2-sol", Effort: "medium"}}
	if got := listModel(w, false); got != "Codex ~sol 6.2 ~medium" {
		t.Errorf("requested model = %q", got)
	}
	w.Usage = &core.WorkerUsage{VerifiedModel: "gpt-6.3-astra", EffectiveModel: "gpt-6.3-astra", EffectiveEffort: "high"}
	if got := listModel(w, false); got != "Codex ✓astra 6.3 ✓high" {
		t.Errorf("reported model = %q", got)
	}
	w.Usage.EffectiveModel = "gpt-6.1-sol"
	if got := listModel(w, false); got != "Codex ✓sol 6.1 ~medium" {
		t.Errorf("reported reroute with unconfirmed effort = %q", got)
	}
	if got := listModel(core.Worker{}, false); got != "Runtime? Model?" {
		t.Errorf("missing settings = %q", got)
	}
}
