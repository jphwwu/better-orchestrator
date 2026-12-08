package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/githubpr"
)

type githubPRReview struct {
	selection string
	input     *draft
	load      *githubPRLoad
	summary   core.GitHubPRSummary
	err       error
}

type githubPRLoad struct {
	refresh bool
}

type githubPRMessage struct {
	load    *githubPRLoad
	summary core.GitHubPRSummary
	err     error
}

func (m *model) loadGitHubPR(refresh bool) tea.Cmd {
	if m.client == nil {
		return nil
	}

	review := &m.changes.github
	load := &githubPRLoad{refresh: refresh}
	review.load, review.err = load, nil
	input := core.GitHubPRInput{WorkerID: m.changes.workerID, PR: review.selection, Refresh: refresh}
	client, parent := m.client, m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()

		summary, err := client.InspectGitHubPR(ctx, input)
		return githubPRMessage{load: load, summary: summary, err: err}
	}
}

func (m model) githubPRKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	review := &m.changes.github
	switch msg.Type {
	case tea.KeyCtrlC:
		return m.trigger("quit")
	case tea.KeyEsc:
		review.input = nil
	case tea.KeyEnter:
		review.selection = strings.TrimSpace(string(review.input.text))
		if m.githubPRSelections == nil {
			m.githubPRSelections = make(map[string]string)
		}
		m.githubPRSelections[m.changes.workerID] = review.selection
		review.input, review.summary = nil, core.GitHubPRSummary{}
		cmd := m.loadGitHubPR(true)
		return m, cmd
	default:
		review.input.editText(msg)
	}

	return m, nil
}

func (m *model) editGitHubPRSelection() {
	review := &m.changes.github
	text := []rune(review.selection)
	review.input = &draft{text: text, cursor: len(text)}
	m.changes.offset = 0
}

func (m model) githubPRLines(width int) []string {
	review := &m.changes.github
	if review.input != nil {
		return []string{"GitHub PR (number, OWNER/REPO#NUMBER or URL, blank for auto)",
			review.input.inputText(m.theme(), width)}
	}

	lines := []string{"GitHub · P select PR"}
	if review.selection != "" {
		lines = append(lines, "Selection "+githubLabel(review.selection))
	}

	switch {
	case review.load != nil && review.load.refresh:
		lines = append(lines, "Refreshing GitHub…")
	case review.err != nil:
		lines = append(lines, githubLabel(review.err.Error()))
	case review.summary.Status == "":
		lines = append(lines, githubpr.NotObserved.Description())
	case review.summary.Status != githubpr.Observed:
		lines = append(lines, review.summary.Status.Description())
	}

	pr := review.summary.Observation
	if pr == nil {
		return lines
	}

	if review.err != nil || review.summary.Stale || time.Since(pr.ObservedAt) >= core.GitHubObservationLifetime {
		lines = append(lines, "Stale GitHub data")
	}
	state := strings.ToLower(githubLabel(pr.State))
	if pr.Draft && pr.State == "OPEN" {
		state = "draft"
	}

	lines = append(lines, "PR "+pr.URL+" · "+state, "Mergeability "+strings.ToLower(githubLabel(pr.Mergeable)),
		"Observed "+pr.ObservedAt.UTC().Format("2006-01-02 15:04:05 UTC"), "PR head "+pr.Head)
	switch review.summary.HeadMatch {
	case "different":
		lines = append(lines, "Local HEAD differs · "+review.summary.LocalHead)
	case "match":
		lines = append(lines, "Local HEAD matches")
	default:
		lines = append(lines, "Local HEAD comparison unavailable")
	}

	dirty := review.summary.LocalDirty
	switch {
	case dirty == nil:
		lines = append(lines, "Local changes unknown")
	case *dirty:
		lines = append(lines, "Local changes remain")
	default:
		lines = append(lines, "Local worktree clean")
	}

	checksState := strings.ToLower(githubLabel(pr.ChecksState))
	if checksState == "expected" {
		checksState = "pending (expected)"
	}
	lines = append(lines, "Checks "+checksState)
	for _, check := range pr.Checks {
		line := "  " + githubLabel(check.Name) + " · " + strings.ToLower(githubLabel(check.State))
		if githubpr.IsFailure(check.State) && check.URL != "" {
			line += " · " + check.URL
		}
		lines = append(lines, line)
	}

	if pr.ReviewDecision != "" {
		lines = append(lines, "Review "+strings.ReplaceAll(strings.ToLower(githubLabel(pr.ReviewDecision)), "_", " "))
	}
	if pr.UnresolvedThreads != nil {
		lines = append(lines, fmt.Sprintf("Unresolved review threads %d", *pr.UnresolvedThreads))
	}

	return lines
}

func githubLabel(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, oneLine(value))
}
