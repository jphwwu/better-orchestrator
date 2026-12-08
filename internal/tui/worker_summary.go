package tui

import (
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// WorkerSummary is what the interface's own classifier and labels say about
// one worker, for a consumer outside the TUI such as the CLI's worker table.
type WorkerSummary struct {
	// Glyph and Word are the worker's state, as the cards and the Inbox table
	// show it.
	Glyph string
	Word  string
	// Color is the state's color in the default theme.
	Color lipgloss.TerminalColor
	// Needs names what waits for the user: "approval", "question" or "both".
	// It is empty when nothing does.
	Needs string
	// Elapsed is how long the worker's active request has run, written as on a
	// card. It is empty while no request is active.
	Elapsed string
	// Runtime is the worker's runtime.
	Runtime string
	// Model is the worker's effective model. It is empty while the runtime's
	// default applies.
	Model string
}

// SummarizeWorker describes one worker of a session's snapshot at now. Its
// state comes from the one classifier the TUI uses, so a worker reads the same
// in the CLI's table as on a card.
func SummarizeWorker(data core.Snapshot, worker core.Worker, now time.Time) WorkerSummary {
	counts := countAttention(attentionItems("", data, worker, nil))
	state := classify(data, worker, counts)

	summary := WorkerSummary{
		Glyph: state.glyph(), Word: stateWord(worker, state), Color: state.color(&themes[0]),
		Runtime: worker.Runtime.Label(), Model: effectiveWorkerModel(worker),
	}
	switch {
	case counts[approvalAttention] > 0 && counts[questionAttention] > 0:
		summary.Needs = "both"
	case counts[approvalAttention] > 0:
		summary.Needs = "approval"
	case counts[questionAttention] > 0:
		summary.Needs = "question"
	}
	if started, ok := activeRequestStart(data, worker); ok {
		summary.Elapsed = formatElapsed(max(0, now.Sub(started)))
	}

	return summary
}

// ScopedWorkers returns the workers of data that a view scoped to scope shows
// at now, and how many idle workers of earlier runs it leaves out. A nil scope
// shows every worker.
func ScopedWorkers(data core.Snapshot, scope *local.RepositoryScope, now time.Time) ([]core.Worker, int) {
	if scope == nil {
		return data.Workers, 0
	}

	scoped, hidden := scopedSnapshot(data, *scope, now)
	return scoped.Workers, hidden
}

// OneLine is untrusted text as one line, cleaned for the terminal like every
// other text the interface shows.
func OneLine(text string) string { return oneLine(text) }
