package tui

import (
	"fmt"
	"slices"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// workerState is what a worker is doing from the user's point of view. It
// decides the glyph and color at the start of a worker card, the counts in the
// header, and the footer's keys.
type workerState int

const (
	// stateNeedsYou is a pending approval or worker question.
	stateNeedsYou workerState = iota
	stateWorking
	stateFailed
	stateReplyUnread
	stateReady
	// stateUnknown is a missing status, or one this build does not know,
	// for example from a newer service. It never counts as ready.
	stateUnknown
)

// workerStates lists every state, most urgent first.
var workerStates = [...]workerState{stateNeedsYou, stateWorking, stateFailed, stateUnknown, stateReplyUnread, stateReady}

// glyph differs per state in shape, so the states stay apart without color.
func (state workerState) glyph() string {
	switch state {
	case stateNeedsYou:
		return "◉"
	case stateWorking:
		return "●"
	case stateFailed:
		return "✕"
	case stateReplyUnread:
		return "◐"
	case stateUnknown:
		return "◌"
	default:
		return "○"
	}
}

func (state workerState) color(s *theme) lipgloss.TerminalColor {
	switch state {
	case stateNeedsYou:
		return s.palette.warning
	case stateWorking:
		return s.palette.running
	case stateFailed:
		return s.palette.failure
	case stateReplyUnread:
		return s.palette.accent
	case stateUnknown:
		return s.palette.muted
	default:
		return s.palette.success
	}
}

func (state workerState) label() string {
	return [...]string{"needs you", "working", "failed", "ready, unread", "ready, read", "unknown status"}[state]
}

// styled is the glyph in the state's color.
func (state workerState) styled(s *theme) string {
	return lipgloss.NewStyle().Foreground(state.color(s)).Render(state.glyph())
}

// stateOf classifies a worker of any session from that session's snapshot.
// It is the one classifier of a worker's state; the worker list's coarser
// sections and the busy check (busyWorker) use the same classification.
func (m model) stateOf(sessionID string, data core.Snapshot, worker core.Worker) workerState {
	return classify(data, worker, countAttention(m.workerAttention(sessionID, data, worker)))
}

// classify is stateOf for a worker whose attention is already counted.
func classify(data core.Snapshot, worker core.Worker, counts attentionCounts) workerState {
	switch {
	case counts[approvalAttention] > 0 || counts[questionAttention] > 0,
		worker.Status == "awaiting approval", worker.Status == "awaiting answer":
		return stateNeedsYou
	case workingStatus(worker.Status):
		return stateWorking
	case !knownStatus(worker.Status):
		// Before the request's outcome: neither a result nor its absence
		// says what a worker with such a status is doing.
		return stateUnknown
	case latestRequestFailed(data, worker):
		return stateFailed
	case counts[replyAttention] > 0:
		return stateReplyUnread
	default:
		return stateReady
	}
}

// knownStatus reports whether status is one this build understands.
func knownStatus(status string) bool {
	switch status {
	case "ready", "awaiting approval", "awaiting answer", "closed",
		// A worker whose runtime never started keeps how its start ended.
		"failed", "canceled", "interrupted":
		return true
	default:
		return workingStatus(status)
	}
}

func (m model) workerState(worker core.Worker) workerState {
	return m.stateOf(m.current, m.data, worker)
}

// latestRequestFailed includes a failure the user has read or archived.
func latestRequestFailed(data core.Snapshot, worker core.Worker) bool {
	return (worker.Status == "ready" || worker.Closed) && data.Requests[worker.LatestRequestID].Status == "failed"
}

// stateCounts counts the workers of a session per state.
func (m model) stateCounts(sessionID string, data core.Snapshot) [len(workerStates)]int {
	var counts [len(workerStates)]int
	for _, worker := range data.Workers {
		counts[m.stateOf(sessionID, data, worker)]++
	}

	return counts
}

// now is the clock of everything the TUI shows as a duration. Tests replace it.
func (m model) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}

	return time.Now()
}

// activeRequestStart is when the request that keeps the worker busy began in
// the current session's snapshot.
func (m model) activeRequestStart(worker core.Worker) (time.Time, bool) {
	return activeRequestStart(m.data, worker)
}

// activeRequestStart is when the request that keeps the worker busy began in
// data, and whether one is active at all.
func activeRequestStart(data core.Snapshot, worker core.Worker) (time.Time, bool) {
	switch worker.Status {
	case "working", "awaiting approval", "awaiting answer", "canceling":
	default:
		return time.Time{}, false
	}

	for _, id := range slices.Backward(worker.RequestIDs) {
		request := data.Requests[id]
		if (request.Status == "working" || request.Status == "canceling") && !request.StartedAt.IsZero() {
			return request.StartedAt, true
		}
	}

	return time.Time{}, false
}

// requestElapsed is how long the worker's active request has run.
func (m model) requestElapsed(worker core.Worker) (time.Duration, bool) {
	started, ok := m.activeRequestStart(worker)
	if !ok {
		return 0, false
	}

	return max(0, m.now().Sub(started)), true
}

// stateDuration is the time the card shows next to the state: how long the
// user has been needed, or how long the active request has run.
func (m model) stateDuration(worker core.Worker, state workerState) (time.Duration, bool) {
	switch state {
	case stateWorking:
		return m.requestElapsed(worker)
	case stateNeedsYou:
		var oldest time.Time
		for _, item := range m.workerAttention(m.current, m.data, worker) {
			if (item.kind == approvalAttention || item.kind == questionAttention) && !item.arrived.IsZero() &&
				(oldest.IsZero() || item.arrived.Before(oldest)) {
				oldest = item.arrived
			}
		}
		if oldest.IsZero() {
			return m.requestElapsed(worker)
		}

		return max(0, m.now().Sub(oldest)), true
	default:
		return 0, false
	}
}

// formatElapsed writes a duration for a header or a card: 0:41, 12:05,
// 1:02:03, and days and hours once it passes a day.
func formatElapsed(d time.Duration) string {
	seconds := int64(max(0, d) / time.Second)
	switch {
	case seconds >= 24*3600:
		return fmt.Sprintf("%dd %dh", seconds/(24*3600), seconds%(24*3600)/3600)
	case seconds >= 3600:
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds%3600/60, seconds%60)
	default:
		return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
	}
}
