package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/githubpr"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestWorktreeFileLinesKeepNamesAndBoundaries(t *testing.T) {
	data := core.WorktreeChanges{
		Committed: core.ChangeSet{Files: []string{"税込"}},
		Staged:    core.ChangeSet{Files: []string{"a"}},
		Unstaged:  core.ChangeSet{Files: []string{"b", "c"}},
		Untracked: []string{"new\nfile"},
	}
	// The two wide characters need four cells. A longer list must
	// neither share its heading nor take the next section as a file.
	const first = `Committed · "税込"   Staged · "a"`
	const rest = "Unstaged\n  \"b\"\n  \"c\"\n" + `Untracked · names only · "new\nfile"`
	for _, tc := range []struct {
		width int
		want  string
	}{
		{33, first},
		{32, strings.Replace(first, "   ", "\n", 1)},
	} {
		got := strings.Join(worktreeFileLines(data, tc.width), "\n")
		if got != tc.want+"\n"+rest {
			t.Errorf("at width %d: %q", tc.width, got)
		}
	}
}

func TestIndependentReviewShowsFindingsAndReviewedRevision(t *testing.T) {
	m := testModel(120, 40)
	r := m.data.Requests["r2"]
	r.Review = &core.Review{Status: "findings", WriterRequestID: "r2", ReviewerRequestID: "review-request",
		Revision: core.RequestRevision{Head: "reviewed-head", Changes: "dirty-hash"},
		Findings: []core.ReviewFinding{{File: "main.go", Line: 27, Message: "Handle the error"}}}
	m.data.Requests["r2"] = r
	find(t, m, "main.go:27 Handle the error")
	m = shortcut(m, tea.KeyF10)
	find(t, m, "Independent review · findings")
	find(t, m, "Reviewed revision reviewed-head + changes dirty-hash")
	find(t, m, "Writer r2 · Reviewer review-request · focus general")
}

func TestCorrectionLoopConversationShowsLinksLimitAndTestLimitations(t *testing.T) {
	m := testModel(120, 50)
	r := m.data.Requests["r2"]
	r.Correction = &core.CorrectionLoop{Round: 1, Limit: 2, StopReason: "clean", Rounds: []core.CorrectionRound{
		{WriterRequestID: "r2", ReviewerRequestID: "first-review"},
		{WriterRequestID: "fix", ReviewerRequestID: "fresh-review", TestReport: "Device test blocked"},
	}}
	m.data.Requests["r2"] = r
	for _, text := range []string{"Correction round 1 of 2", "Writer fix · Reviewer fresh-review", "No observed test", "Device test blocked", "Loop stopped · clean"} {
		find(t, m, text)
	}
	m = shortcut(m, tea.KeyF10)
	find(t, m, "Correction round 1 of 2")
	find(t, m, "Writer fix · Reviewer fresh-review")
}

func TestF10RefreshesLocalEvidenceAlongsideGitHub(t *testing.T) {
	for name, inbox := range map[string]bool{"main": false, "Inbox": true} {
		t.Run(name, func(t *testing.T) { testWorktreeEvidence(t, inbox) })
	}
}

func testWorktreeEvidence(t *testing.T, inbox bool) {
	t.Helper()
	m := testModel(120, 45)
	m.client = &local.Client{}
	m.inboxOpen = inbox
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api", Branch: "worker", BaseCommit: "base"}
	original := core.RequestRevision{Head: "head", Changes: "original"}
	edited := core.RequestRevision{Head: "head", Changes: "edited"}
	r := m.data.Requests["r1"]
	r.ToolGroups[0].TestedRevision = original
	r.Review = &core.Review{Status: "clean", WriterRequestID: "r1", ReviewerRequestID: "review-request", Revision: original}
	m.data.Requests["r1"] = r

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyF10})
	m = next.(model)
	if cmd == nil || m.changes == nil || m.changes.workerID != "w1" {
		t.Fatal("F10 did not open the selected worker's changes")
	}
	first, github := m.changes.load, m.changes.github.load
	if first == nil || github == nil {
		t.Fatal("F10 did not start both inspections")
	}
	find(t, m, "Inspecting worktree…")
	next, _ = m.Update(worktreeChangesMessage{load: first, data: core.WorktreeChanges{
		Revision: original, Unstaged: core.ChangeSet{Patch: "+updated file"},
	}})
	next, _ = next.Update(githubPRMessage{load: github, summary: core.GitHubPRSummary{
		Status: githubpr.Observed, Observation: &githubpr.Observation{
			Head: "head", State: "OPEN", URL: "https://github.com/org/repo/pull/12", ObservedAt: time.Now(),
		},
	}})
	m = next.(model)
	find(t, m, "Test applies to current checkout")
	find(t, m, "Review applies to current checkout")
	find(t, m, "https://github.com/org/repo/pull/12")
	find(t, m, "+updated file")

	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = next.(model)
	if cmd == nil || m.changes.load == nil || m.changes.load == first || m.changes.github.load == nil || !m.changes.github.load.refresh {
		t.Fatal("refresh did not start new local and GitHub inspections")
	}
	find(t, m, "Test match unverified")
	find(t, m, "Review match unverified")
	find(t, m, "Refreshing GitHub")

	next, _ = m.Update(worktreeChangesMessage{load: first, data: core.WorktreeChanges{Revision: original}})
	m = next.(model)
	find(t, m, "Review match unverified")
	next, _ = m.Update(worktreeChangesMessage{load: m.changes.load, data: core.WorktreeChanges{Revision: edited}})
	next, _ = next.Update(githubPRMessage{load: m.changes.github.load, summary: core.GitHubPRSummary{Status: githubpr.Offline}})
	m = next.(model)
	find(t, m, "Result passed (exit 0)")
	find(t, m, "Test request r1")
	find(t, m, "Checkout changed since test")
	find(t, m, "Independent review · clean")
	find(t, m, "Writer r1 · Reviewer review-request")
	find(t, m, "Checkout changed since review")
	find(t, m, "GitHub unreachable")
	if m.data.Requests["r1"].ResultRead || len(m.readingResults) != 0 || len(m.readResults) != 0 {
		t.Fatal("opening or refreshing changes marked the result read")
	}
}

func TestWorktreeReviewJumpUsesLatestIdentifiableTest(t *testing.T) {
	m := testModel(120, 30)
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api", Branch: "worker", BaseCommit: "base"}
	request := m.data.Requests["r2"]
	request.ToolGroups = []core.ToolGroup{
		{TurnID: "t2", ItemID: "test", Kind: "exec", Call: "/bin/zsh -lc 'go test ./internal/...'",
			Status: "completed", StartedAt: time.Date(2026, 11, 28, 9, 10, 11, 0, time.UTC)},
		{TurnID: "t2", ItemID: "list", Kind: "exec", Call: "go test -list=Test ./internal/...", Status: "completed"},
		{TurnID: "t2", ItemID: "version", Kind: "exec", Call: "go test --version", Status: "failed"},
		{TurnID: "t2", ItemID: "echo", Kind: "exec", Call: "echo go test", Status: "completed"},
	}
	m.data.Requests["r2"] = request

	x, y := find(t, m, "F10 changes")
	m = click(m, x, y)
	find(t, m, "go test ./internal/...")
	find(t, m, "2026-11-28 09:10:11 UTC")
	find(t, m, "Result unavailable")
	x, y = find(t, m, "Enter test source")
	m = click(m, x, y)
	find(t, m, "› ▾ exec /bin/zsh")
}

func TestWorktreeReviewKeepsTheLastTestRunAfterInspectionCommands(t *testing.T) {
	m := testModel(120, 30)
	request := m.data.Requests["r2"]
	exit := 0
	for _, command := range []string{
		"go test -c ./internal/tui", "go test -n ./...", "go test -exec true ./...",
		"go test --list=Test ./...", "go test ./... -args -test.list=Test", "go test --help",
		"pytest --version", "python3 -m pytest --collect-only", "env CI=1 py.test -V",
		`/bin/zsh -lc 'pytest --co tests && echo listed'`, `pytest "--collect-only"`,
		"make test --dry-run", "gradlew test -m", "cargo test --no-run", "ctest --show-only=json-v1",
		"vitest list", "jest --listTests", "npm test -- --help",
	} {
		request.ToolGroups = append(request.ToolGroups, core.ToolGroup{
			TurnID: "t2", ItemID: command, Kind: "exec", Call: command, Status: "completed", ExitCode: &exit,
		})
	}
	m.data.Requests["r2"] = request

	run := m.latestTestRun()
	if run == nil || run.ItemID != "i" || !strings.Contains(strings.Join(testRunLines(run), "\n"), "Result passed (exit 0)") {
		t.Fatalf("latest run should be the earlier actual test run, got %v", testRunLines(run))
	}
}

func TestEscapeFromWorktreeReviewKeepsScrolledConversationAndDraft(t *testing.T) {
	for name, inbox := range map[string]bool{"main": false, "Inbox": true} {
		t.Run(name, func(t *testing.T) {
			m := testModel(100, 24)
			m.client = &local.Client{}
			m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
			m.inboxOpen, m.inboxNeedsReading = inbox, inbox
			m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api", Branch: "worker", BaseCommit: "base"}
			request := m.data.Requests["r1"]
			request.Reply = "First passage\n" + strings.Repeat("More conversation\n", 40) + "End of conversation"
			m.data.Requests["r1"] = request
			m.historySections = map[historySectionKey]historySectionMode{m.historyKey("w1", "r1", historyReply): historyFull}
			m = typeText(m, "Draft for this worker")
			m = shortcut(m, tea.KeyPgUp)
			m = shortcut(m, tea.KeyPgUp)
			if m.offset == 0 {
				t.Fatal("the test did not scroll the conversation")
			}
			before := m
			beforeScreen := strings.Join(screen(m), "\n")

			m = shortcut(m, tea.KeyF10)
			find(t, m, "Worktree changes")
			find(t, m, "Inspecting worktree…")
			load := m.changes.load
			m = shortcut(m, tea.KeyEsc)
			m = deliver(m, worktreeChangesMessage{load: load, data: core.WorktreeChanges{Path: "/late/diff"}})
			if m.inboxShown() != inbox || m.inboxNeedsReading != before.inboxNeedsReading || m.workerGrouping() != before.workerGrouping() ||
				m.currentListSelection() != before.currentListSelection() || m.offset != before.offset {
				t.Fatal("returning changed the screen, filter, grouping, selection or scroll position")
			}
			if m.changes != nil || m.data.Requests["r1"].ResultRead || len(m.readingResults) != 0 || len(m.readResults) != 0 ||
				m.drafts["w1"].pending || string(m.drafts["w1"].text) != "Draft for this worker" {
				t.Fatal("opening changes read a result, sent a request or accepted a late result")
			}
			if after := strings.Join(screen(m), "\n"); after != beforeScreen {
				t.Fatalf("conversation changed after review:\n%s", after)
			}
		})
	}
}

func TestInboxF10AndHelpClickReviewTheSameDemoWorker(t *testing.T) {
	m := newDemoModel(t.Context())
	m = shortcut(m, tea.KeyCtrlL)
	m.selectWorker(2) // The second writer has a committed patch.
	worker := m.data.Workers[m.selected]
	find(t, m, "Docs update")
	find(t, m, "F10 changes")

	help, x, y := scrollHelpTo(t, typeText(m, "?"), "Changes in the worktree")
	direct := shortcut(shortcut(help, tea.KeyEsc), tea.KeyF10)
	clicked := click(help, x, y)
	for _, reviewed := range []model{direct, clicked} {
		if reviewed.changes == nil || reviewed.changes.workerID != worker.ID || reviewed.help != nil {
			t.Fatal("F10 and the help click should open the same worker's changes")
		}
		find(t, reviewed, "+## Quick Start")
	}
	if direct.View() != clicked.View() {
		t.Fatal("F10 and the help click showed different changes")
	}
}

func TestInboxF10WithNoWorktreeOrWithASectionSelected(t *testing.T) {
	m := newDemoModel(t.Context())
	m = shortcut(m, tea.KeyCtrlL)
	m.selectWorker(1)
	if strings.Contains(footerText(m), "F10 changes") {
		t.Fatal("the footer offered changes for the worker without a worktree")
	}
	m = shortcut(m, tea.KeyF10)
	find(t, m, "No assigned worktree")
	if m.changes.workerID != "worker_demo_tests" || m.changes.data.Path != "" {
		t.Fatal("the read-only worker showed another worker's worktree")
	}

	m = shortcut(m, tea.KeyEsc)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
	m.focusSection(m.sectionKey(m.selected))
	m = shortcut(m, tea.KeyF10)
	if !m.inboxShown() || m.changes != nil || m.focusedSection == nil {
		t.Fatal("F10 opened a worktree while a section header was focused")
	}
}

func TestInboxIgnoresTheDiffOfAWorkerThatClosedDuringLoading(t *testing.T) {
	for name, closeWorker := range map[string]func(core.Snapshot) core.Snapshot{
		"removed from list": func(data core.Snapshot) core.Snapshot {
			data.Workers = data.Workers[1:]
			return data
		},
		"still in snapshot": func(data core.Snapshot) core.Snapshot {
			data.Workers[0].Closed = true
			return data
		},
		"worktree removed": func(data core.Snapshot) core.Snapshot {
			data.Workers[0].WorktreeRemoved = true
			return data
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := testModel(80, 24)
			m.inboxOpen = true
			m.client = &local.Client{}
			m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api"}
			m.data.Workers[1].Worktree = &core.Worktree{Path: "/src/docs"}
			m = shortcut(m, tea.KeyF10)
			if m.changes == nil || m.changes.load == nil {
				t.Fatal("F10 did not start loading")
			}
			oldLoad := m.changes.load

			m = deliver(m, snapshot(m, closeWorker(withRequests(m))))
			if !m.inboxShown() || m.changes != nil {
				t.Fatal("closing the selected worker left a diff over the Inbox")
			}

			m.selectWorker(len(m.data.Workers) - 1)
			m = shortcut(m, tea.KeyF10)
			if m.changes == nil || m.changes.workerID != "w2" {
				t.Fatal("F10 did not open the newly selected worker's worktree")
			}
			newLoad := m.changes.load
			m = deliver(m, worktreeChangesMessage{load: oldLoad, data: core.WorktreeChanges{Path: "/src/api"}})
			if m.changes.load != newLoad || m.changes.data.Path != "" {
				t.Fatal("the late result replaced the newly selected worker's diff")
			}
		})
	}
}
