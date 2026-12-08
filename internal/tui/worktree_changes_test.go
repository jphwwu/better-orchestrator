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
	m := testModel(120, 45)
	m.client = &local.Client{}
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api", Branch: "worker", BaseCommit: "base"}
	original := core.RequestRevision{Head: "head", Changes: "original"}
	edited := core.RequestRevision{Head: "head", Changes: "edited"}
	r := m.data.Requests["r1"]
	r.ToolGroups[0].TestedRevision = original
	r.Review = &core.Review{Status: "clean", WriterRequestID: "r1", ReviewerRequestID: "review-request", Revision: original}
	m.data.Requests["r1"] = r

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyF10})
	m = next.(model)
	first, github := m.changes.load, m.changes.github.load
	if cmd == nil || first == nil || github == nil {
		t.Fatal("F10 did not start both inspections")
	}
	next, _ = m.Update(worktreeChangesMessage{load: first, data: core.WorktreeChanges{Revision: original}})
	next, _ = next.Update(githubPRMessage{load: github, summary: core.GitHubPRSummary{
		Status: githubpr.Observed, Observation: &githubpr.Observation{
			Head: "head", State: "OPEN", URL: "https://github.com/org/repo/pull/12", ObservedAt: time.Now(),
		},
	}})
	m = next.(model)
	find(t, m, "Test applies to current checkout")
	find(t, m, "Review applies to current checkout")
	find(t, m, "https://github.com/org/repo/pull/12")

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
	m := testModel(100, 24)
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api", Branch: "worker", BaseCommit: "base"}
	request := m.data.Requests["r1"]
	request.Reply = "First passage\n" + strings.Repeat("More conversation\n", 40) + "End of conversation"
	m.data.Requests["r1"] = request
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Draft for this worker")})
	m = next.(model)

	m = shortcut(m, tea.KeyCtrlU)
	m = shortcut(m, tea.KeyCtrlU)
	before := strings.Join(screen(m), "\n")
	m = shortcut(m, tea.KeyF10)
	find(t, m, "Worktree changes")
	m = shortcut(m, tea.KeyEsc)
	after := strings.Join(screen(m), "\n")
	if after != before {
		t.Fatalf("conversation changed after review:\n%s", after)
	}
}
