package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// nineSteps is a finished request like the one in the spec's mock-up: nine
// tool groups in 52 seconds, one of them a passing test run.
func nineSteps() []core.ToolGroup {
	exit := 0
	calls := []string{"cat durations.py", "cat test_durations.py", "apply_patch durations.py", "apply_patch test_durations.py",
		"python3 -m pytest -q", "git status", "git diff", "git add durations.py test_durations.py", "git commit -m add"}

	var groups []core.ToolGroup
	for index, call := range calls {
		groups = append(groups, core.ToolGroup{TurnID: "t", ItemID: fmt.Sprintf("item%d", index), Kind: "exec",
			Call: call, Status: "completed", ExitCode: &exit})
	}

	return groups
}

func summaryModel(width int) model {
	m := testModel(width, 30)
	started := time.Date(2026, 12, 7, 11, 33, 0, 0, time.UTC)
	request := m.data.Requests["r1"]
	request.ToolGroups = nineSteps()
	request.StartedAt, request.FinishedAt = started, started.Add(52*time.Second)
	m.data.Requests["r1"] = request

	return m
}

func TestFinishedRequestShowsOneSummaryLineBetweenTaskAndReply(t *testing.T) {
	for _, width := range []int{120, 80, 50} {
		m := summaryModel(width)
		lines := screen(m)
		text := strings.Join(lines, "\n")

		for _, folded := range []string{"exec cat durations.py", "exec git commit", "exec python3"} {
			if strings.Contains(text, folded) {
				t.Errorf("%d columns: a finished request still shows %q:\n%s", width, folded, text)
			}
		}

		_, task := find(t, m, "Implement the feature.")
		_, summary := find(t, m, "▸ 9 steps · 52s · tests ✓")
		_, reply := find(t, m, "Worker reply")
		if !(task < summary && summary < reply) {
			t.Errorf("%d columns: the summary is not between task (%d) and reply (%d): line %d", width, task, reply, summary)
		}
	}
}

func TestSummaryShowsTheResultOfTheLatestTestRun(t *testing.T) {
	failed, passed := 1, 0
	for _, test := range []struct {
		name   string
		groups []core.ToolGroup
		want   string
	}{
		{"passed", []core.ToolGroup{{ItemID: "a", Kind: "exec", Call: "go test ./...", Status: "completed", ExitCode: &passed}}, "▸ 1 step · tests ✓"},
		{"failed", []core.ToolGroup{{ItemID: "a", Kind: "exec", Call: "go test ./...", Status: "failed", ExitCode: &failed}}, "▸ 1 step · tests ✕ · 1 failed"},
		{"the latest run counts", []core.ToolGroup{
			{ItemID: "a", Kind: "exec", Call: "go test ./...", Status: "failed", ExitCode: &failed},
			{ItemID: "b", Kind: "exec", Call: "go test ./...", Status: "completed", ExitCode: &passed},
		}, "▸ 2 steps · tests ✓ · 1 failed"},
		{"no exit code", []core.ToolGroup{{ItemID: "a", Kind: "exec", Call: "go test ./...", Status: "completed"}}, "▸ 1 step · tests ?"},
		{"not a test", []core.ToolGroup{{ItemID: "a", Kind: "exec", Call: "git status", Status: "completed", ExitCode: &passed}}, "▸ 1 step"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := testModel(120, 30)
			request := m.data.Requests["r1"]
			request.ToolGroups = test.groups
			m.data.Requests["r1"] = request

			_, row := find(t, m, test.want)
			if line := screen(m)[row]; !strings.Contains(test.want, "tests") && strings.Contains(line, "tests") {
				t.Errorf("a request without a test run mentions tests: %q", line)
			}
		})
	}
}

func TestSummaryNamesFailedStepsAndDeniedApprovals(t *testing.T) {
	m := testModel(120, 30)
	request := m.data.Requests["r1"]
	request.ToolGroups = []core.ToolGroup{
		{ItemID: "a", Kind: "exec", Call: "make build", Status: "failed"},
		{ItemID: "b", Kind: "exec", Call: "make lint", Status: "failed"},
		{ItemID: "c", Kind: "exec", Call: "curl example.test", Status: "declined"},
		{ItemID: "d", Kind: "exec", Call: "ls", Status: "completed"},
	}
	request.Approvals = []core.Approval{
		{ID: "approval_1", Operation: runtime.Operation{ItemID: "c"}, State: "denied", Reason: "network access is not allowed"},
		{ID: "approval_2", State: "allowed"},
	}
	m.data.Requests["r1"] = request

	find(t, m, "▸ 4 steps · 2 failed · 1 denied")
}

func TestRequestDurationIsShortAndEmptyWithoutTimes(t *testing.T) {
	start := time.Date(2026, 12, 7, 11, 33, 0, 0, time.UTC)
	for _, test := range []struct {
		took time.Duration
		want string
	}{
		{0, "0s"}, {52 * time.Second, "52s"}, {59*time.Second + 600*time.Millisecond, "1m"},
		{2*time.Minute + 10*time.Second, "2m 10s"}, {5 * time.Minute, "5m"},
		{time.Hour, "1h"}, {time.Hour + 5*time.Minute + 30*time.Second, "1h 5m"},
	} {
		request := core.Request{StartedAt: start, FinishedAt: start.Add(test.took)}
		if got := requestDuration(request); got != test.want {
			t.Errorf("%v: got %q, want %q", test.took, got, test.want)
		}
	}

	for name, request := range map[string]core.Request{
		"no start":       {FinishedAt: start},
		"no finish":      {StartedAt: start},
		"finish earlier": {StartedAt: start, FinishedAt: start.Add(-time.Second)},
	} {
		if got := requestDuration(request); got != "" {
			t.Errorf("%s: got %q, want no duration", name, got)
		}
	}
}

func TestActiveRequestsAreNeverFolded(t *testing.T) {
	for _, status := range []string{"queued", "working", "canceling", "awaiting approval", "awaiting answer"} {
		t.Run(status, func(t *testing.T) {
			m := summaryModel(120)
			request := m.data.Requests["r1"]
			request.Status = status
			m.data.Requests["r1"] = request

			text := strings.Join(screen(m), "\n")
			for _, want := range []string{"▸ exec cat durations.py", "▸ exec git commit -m add"} {
				if !strings.Contains(text, want) {
					t.Errorf("an active request hides %q:\n%s", want, text)
				}
			}
			if strings.Contains(text, "9 steps") {
				t.Errorf("an active request shows a summary:\n%s", text)
			}
		})
	}
}

func TestRequestFoldsWhenItFinishes(t *testing.T) {
	m := summaryModel(120)
	request := m.data.Requests["r1"]
	request.Status = "working"
	m.data.Requests["r1"] = request
	find(t, m, "▸ exec git commit -m add")

	request.Status = "completed"
	m.data.Requests["r1"] = request
	find(t, m, "▸ 9 steps · 52s · tests ✓")
	if strings.Contains(strings.Join(screen(m), "\n"), "exec git commit") {
		t.Error("the finished request kept its groups open")
	}
}

func TestEveryFinishedStatusFolds(t *testing.T) {
	for _, status := range []string{"completed", "failed", "canceled", "interrupted"} {
		m := summaryModel(120)
		request := m.data.Requests["r1"]
		request.Status = status
		m.data.Requests["r1"] = request
		find(t, m, "▸ 9 steps")
	}
}

func TestRequestWithoutToolGroupsHasNoSummary(t *testing.T) {
	m := testModel(120, 30)
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "0 steps") || strings.Contains(strings.SplitN(text, "User · queued", 2)[1], "step") {
		t.Errorf("a request without tool groups shows a summary:\n%s", text)
	}
}

func TestCtrlOExpandsAndFoldsTheSummaryAndEachGroupStillExpandsOnItsOwn(t *testing.T) {
	m := summaryModel(120)
	find(t, m, "▸ 9 steps")

	m = shortcut(m, tea.KeyCtrlN)
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ 9 steps · 52s · tests ✓")
	find(t, m, "▸ exec cat durations.py")
	find(t, m, "▸ exec git commit -m add")
	if strings.Contains(strings.Join(screen(m), "\n"), "Output") {
		t.Fatal("expanding the summary expanded its groups")
	}

	m = shortcut(m, tea.KeyCtrlN)
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ exec cat durations.py")
	find(t, m, "Call cat durations.py")
	find(t, m, "▸ exec git commit -m add")

	m = shortcut(m, tea.KeyCtrlP)
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▸ 9 steps")
	if strings.Contains(strings.Join(screen(m), "\n"), "exec cat durations.py") {
		t.Fatal("folding the summary left its groups on screen")
	}

	// The group keeps its own state while its summary is folded.
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "▾ exec cat durations.py")
}

func TestClickExpandsAndFoldsTheSummary(t *testing.T) {
	m := summaryModel(120)

	x, y := find(t, m, "▸ 9 steps")
	m = click(m, x, y)
	find(t, m, "▾ 9 steps")
	find(t, m, "▸ exec git commit -m add")

	x, y = find(t, m, "▾ 9 steps")
	m = click(m, x, y)
	find(t, m, "▸ 9 steps")
	if strings.Contains(strings.Join(screen(m), "\n"), "exec git commit") {
		t.Fatal("a second click did not fold the summary")
	}
}

func TestCtrlPAndCtrlNMoveOverSummariesAndOverTheGroupsOfAnExpandedOne(t *testing.T) {
	m := testModel(120, 40)
	first := m.data.Requests["r1"]
	first.ToolGroups = []core.ToolGroup{
		{TurnID: "t", ItemID: "a1", Kind: "exec", Call: "echo first-a", Status: "completed"},
		{TurnID: "t", ItemID: "a2", Kind: "exec", Call: "echo first-b", Status: "completed"},
	}
	m.data.Requests["r1"] = first

	second := core.Request{Receipt: core.Receipt{WorkerID: "w1", RequestID: "r1b"}, Task: "Again.", Sender: core.Coordinator,
		Status: "completed", Reply: "Again done.",
		ToolGroups: []core.ToolGroup{{TurnID: "t2", ItemID: "b1", Kind: "exec", Call: "echo second-a", Status: "completed"}}}
	m.data.Requests["r1b"] = second
	m.data.Workers[0].RequestIDs = []string{"r1", "r1b", "r2"}

	// Two folded summaries are two stops.
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ 2 steps")
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ 1 step")
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ 1 step")
	m = shortcut(m, tea.KeyCtrlP)
	find(t, m, "› ▸ 2 steps")

	// Expanding the first adds its groups between the two summaries.
	m = shortcut(m, tea.KeyCtrlO)
	for _, want := range []string{"› ▸ exec echo first-a", "› ▸ exec echo first-b", "› ▸ 1 step"} {
		m = shortcut(m, tea.KeyCtrlN)
		find(t, m, want)
	}
	m = shortcut(m, tea.KeyCtrlP)
	find(t, m, "› ▸ exec echo first-b")
}

func TestFocusedGroupOfARequestThatJustFinishedFallsBackToItsSummary(t *testing.T) {
	m := summaryModel(120)
	request := m.data.Requests["r1"]
	request.Status = "working"
	m.data.Requests["r1"] = request

	m = shortcut(m, tea.KeyCtrlN)
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ exec cat test_durations.py")

	// The request finishes while the group has the focus: its summary takes over.
	request.Status = "completed"
	m.data.Requests["r1"] = request
	find(t, m, "▸ 9 steps")
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ 9 steps")
	find(t, m, "▸ exec cat test_durations.py")
}

func TestEnterInChangesViewExpandsTheRequestOfTheTestRun(t *testing.T) {
	m := summaryModel(120)
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api", Branch: "worker", BaseCommit: "base"}
	find(t, m, "▸ 9 steps")

	x, y := find(t, m, "F10 changes")
	m = click(m, x, y)
	x, y = find(t, m, "Enter test source")
	m = click(m, x, y)

	find(t, m, "▾ 9 steps")
	find(t, m, "› ▾ exec python3 -m pytest -q")
	find(t, m, "Call python3 -m pytest -q")
}

func TestArchiveFoldsFinishedRequestsAndNavigatesLikeTheLiveConversation(t *testing.T) {
	m := summaryModel(120)
	worker, request := m.data.Workers[0], m.data.Requests["r1"]
	worker.Closed, worker.Status = true, "closed"
	worker.RequestIDs = []string{"r1"}
	m.archive = &archiveView{reading: true, workers: []local.ArchivedWorker{{
		SessionLabel:         "saved",
		ArchivedConversation: core.ArchivedConversation{Worker: worker, Requests: map[string]core.Request{"r1": request}},
	}}}

	find(t, m, "▸ 9 steps · 52s · tests ✓")
	if strings.Contains(strings.Join(screen(m), "\n"), "exec git commit") {
		t.Fatal("the archive shows a folded group")
	}

	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ 9 steps")
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ 9 steps")
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ exec cat durations.py")
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "Call cat durations.py")
}

func TestSummaryFitsNarrowTerminalsAndLongTexts(t *testing.T) {
	for _, width := range []int{50, 65, 80, 120} {
		m := summaryModel(width)
		request := m.data.Requests["r1"]
		request.Approvals = []core.Approval{{ID: "a", State: "denied"}}
		request.ToolGroups[0].Status = "failed"
		m.data.Requests["r1"] = request

		assertPaneIntact(t, m, fmt.Sprintf("%d columns", width))
		find(t, m, "▸ 9 steps")
	}
}

func TestSummaryCountsMCPCallsPerServer(t *testing.T) {
	for _, test := range []struct {
		runtime core.Runtime
		want    string
	}{
		{core.RuntimeCodex, "▸ 2 steps · MCP docs 2 (1 failed), unused 0"},
		// OpenCode steps do not name the server: no count, not 0.
		{core.RuntimeOpenCode, "▸ 2 steps · MCP docs ?, unused ?"},
	} {
		t.Run(string(test.runtime), func(t *testing.T) {
			m := testModel(120, 30)
			m.data.Workers[0].Runtime = test.runtime
			m.data.Workers[0].MCPServers = []string{"docs", "unused"}
			request := m.data.Requests["r1"]
			request.ToolGroups = []core.ToolGroup{
				{ItemID: "a", Kind: "MCP tool", MCPServer: "docs", Call: "docs/search", Status: "completed"},
				{ItemID: "b", Kind: "MCP tool", MCPServer: "docs", Call: "docs/fetch", Status: "failed"},
			}
			if test.runtime == core.RuntimeOpenCode {
				request.ToolGroups[0].MCPServer, request.ToolGroups[1].MCPServer = "", ""
			}
			m.data.Requests["r1"] = request

			find(t, m, test.want)
		})
	}
}
