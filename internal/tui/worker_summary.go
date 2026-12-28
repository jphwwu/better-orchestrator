package tui

import (
	"fmt"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// WorkerSummary describes one worker in the CLI's worker table.
type WorkerSummary struct {
	// Glyph and Word describe the worker's state and unread failure indicator.
	Glyph string
	Word  string
	// RequestNote records an interruption or an unknown outcome separately
	// from worker availability and unread results.
	RequestNote string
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
	// Silence is how long the worker's runtime has sent nothing, written "45 s"
	// or "12 min". It is empty unless the silence is shown: the request is
	// stalled, or silent longer than the silence threshold.
	Silence string
}

// SummarizeWorker describes one worker of a session's snapshot at now. Its
// state uses the TUI classifier and preserves the CLI's unread failure marker.
func SummarizeWorker(data core.Snapshot, worker core.Worker, now time.Time) WorkerSummary {
	counts := countAttention(attentionItems("", data, worker, nil))
	state := classify(data, worker, counts)
	// The CLI table has historically shown an unread failure in the state
	// column. The TUI has room for a separate marker.
	if counts[failureAttention] > 0 && (state == stateReady || state == stateReplyUnread) {
		state = stateFailed
	}

	summary := WorkerSummary{
		Glyph: state.glyph(), Word: stateWord(data, worker, state), Color: state.color(&themes[0]),
		RequestNote: requestNote(data, worker),
		Runtime:     worker.Runtime.Label(), Model: effectiveWorkerModel(worker),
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
	if state == stateWorking {
		summary.Silence = silenceText(worker)
	}

	if worker.Status == "ready" && checkWarning(data.Requests[worker.LatestRequestID]) != "" {
		summary.Color = themes[0].palette.warning
	}
	return summary
}

// silenceText is how long a working worker's runtime has been silent, as the
// stall or the silence display reports it, or empty when neither is shown.
func silenceText(worker core.Worker) string {
	var seconds int
	switch {
	case worker.Stalled != nil:
		seconds = worker.Stalled.Seconds
	case worker.ModelSilence != nil:
		seconds = worker.ModelSilence.Seconds
	default:
		return ""
	}

	if quiet := time.Duration(seconds) * time.Second; quiet >= time.Minute {
		return fmt.Sprintf("%d min", int(quiet/time.Minute))
	}
	return fmt.Sprintf("%d s", seconds)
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
