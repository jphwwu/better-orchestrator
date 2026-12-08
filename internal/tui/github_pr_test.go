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

func TestGitHubRefreshReturnsACommandWithoutWaiting(t *testing.T) {
	m := testModel(120, 35)
	m.client = &local.Client{}
	m.changes = &worktreeReview{workerID: "w1"}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = next.(model)
	first := m.changes.github.load
	if cmd == nil || first == nil || !first.refresh {
		t.Fatal("refresh did not start a background command")
	}
	find(t, m, "Refreshing GitHub")

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	m = next.(model)
	if m.changes.github.input == nil {
		t.Fatal("PR selection editor did not appear")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("org/repo#12"), Paste: true})
	next, cmd = next.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	second := m.changes.github.load
	if cmd == nil || second == nil || first == second || m.githubPRSelections["w1"] != "org/repo#12" {
		t.Fatal("explicit selection did not start a new refresh")
	}

	next, _ = m.Update(githubPRMessage{load: first, summary: core.GitHubPRSummary{Status: githubpr.Missing}})
	m = next.(model)
	if m.changes.github.load != second || m.changes.github.summary.Status == githubpr.Missing {
		t.Fatal("a response for the superseded selection changed the pane")
	}
}

func TestGitHubSummaryShowsStaleRemoteAndLocalStates(t *testing.T) {
	m := testModel(120, 35)
	dirty, unresolved := true, 3
	m.changes = &worktreeReview{workerID: "w1", github: githubPRReview{summary: core.GitHubPRSummary{
		Status: githubpr.Offline, Stale: true, LocalHead: "local", HeadMatch: "different", LocalDirty: &dirty,
		Observation: &githubpr.Observation{
			Head: "remote", URL: "https://github.com/org/repo/pull/12", State: "OPEN", Draft: true,
			Mergeable: "CONFLICTING", ObservedAt: time.Date(2026, 12, 6, 13, 30, 0, 0, time.UTC),
			ChecksState: "PENDING", ReviewDecision: "CHANGES_REQUESTED", UnresolvedThreads: &unresolved,
			Checks: []githubpr.Check{{Name: "\x1b[31mbuild\x1b[0m", State: "FAILURE", URL: "https://example.com/check"}},
		},
	}}}

	view := strings.Join(m.worktreeChangesLines(120), "\n")
	for _, line := range []string{"GitHub unreachable", "Stale GitHub data", "https://github.com/org/repo/pull/12 · draft",
		"Mergeability conflicting", "Observed 2026-12-06 13:30:00 UTC", "PR head remote", "Local HEAD differs · local",
		"Local changes remain", "Checks pending", "build · failure · https://example.com/check", "Review changes requested",
		"Unresolved review threads 3", "Untracked · none"} {
		if !strings.Contains(view, line) {
			t.Errorf("missing %q in worktree view:\n%s", line, view)
		}
	}
	if strings.ContainsRune(view, '\x1b') {
		t.Fatal("GitHub text retained its ANSI escape sequence")
	}
}
