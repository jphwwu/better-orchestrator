package tui

import (
	"context"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const changeCountTimeout = 10 * time.Second

// changeCount is what a worker's card shows next to its branch: the files that
// differ from the commit the worktree started from, and the files Git does not
// track yet.
type changeCount struct {
	changed   int
	untracked int
	// known is false when the last count failed or the worktree is gone.
	known bool
}

// countChanges counts a worktree's changed files once each, however many of
// the committed, staged and unstaged comparisons list them.
func countChanges(data core.WorktreeChanges) changeCount {
	if data.Unavailable != "" {
		return changeCount{}
	}

	var changed []string
	for _, files := range [][]string{data.Committed.Files, data.Staged.Files, data.Unstaged.Files} {
		for _, file := range files {
			if !slices.Contains(changed, file) {
				changed = append(changed, file)
			}
		}
	}

	return changeCount{changed: len(changed), untracked: len(data.Untracked), known: true}
}

type changeCountMessage struct {
	service  serviceIdentity
	workerID string
	data     core.WorktreeChanges
	err      error
}

// writingRole is the role of a worker with a worktree of its own.
const writingRole = string(worker.Writing)

// hasCountableWorktree reports a worker whose card shows branch and changes.
func hasCountableWorktree(worker core.Worker) bool {
	return worker.Role == writingRole && worker.Worktree != nil && !worker.WorktreeRemoved && !worker.Closed
}

// busyWorker is a worker with a request in progress, including one that waits
// for the user.
func (m model) busyWorker(worker core.Worker) bool {
	state := m.workerState(worker)
	return state == stateWorking || state == stateNeedsYou
}

// refreshChangeCounts starts a count, off the update loop, for every writing
// worker whose count is missing or whose request has just ended.
func (m *model) refreshChangeCounts() tea.Cmd {
	if m.client == nil {
		return nil
	}

	var commands []tea.Cmd
	busy := make(map[string]bool, len(m.data.Workers))
	for _, worker := range m.data.Workers {
		if !hasCountableWorktree(worker) {
			continue
		}

		busy[worker.ID] = m.busyWorker(worker)
		_, counted := m.changeCounts[worker.ID]
		finished := m.wasBusy[worker.ID] && !busy[worker.ID]
		if !counted || finished {
			commands = append(commands, m.loadChangeCount(worker.ID))
		}
	}

	m.wasBusy = busy
	return tea.Batch(commands...)
}

// loadChangeCount counts one worktree. A second count of the same worker
// waits for the first, so a slow repository cannot pile up requests.
func (m *model) loadChangeCount(workerID string) tea.Cmd {
	if m.client == nil || m.countLoads[workerID] {
		return nil
	}

	if m.countLoads == nil {
		m.countLoads = make(map[string]bool)
	}
	if m.changeCounts == nil {
		m.changeCounts = make(map[string]changeCount)
	}

	// An entry that is not known yet keeps the worker from being counted again
	// on every refresh while the first count runs.
	if _, counted := m.changeCounts[workerID]; !counted {
		m.changeCounts[workerID] = changeCount{}
	}

	m.countLoads[workerID] = true
	client, parent := m.client, m.ctx
	service := m.currentService()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, changeCountTimeout)
		defer cancel()

		data, err := client.WorktreeChangeSummary(ctx, workerID)
		return changeCountMessage{service: service, workerID: workerID, data: data, err: err}
	}
}

func (m *model) finishChangeCount(msg changeCountMessage) {
	if msg.service != (serviceIdentity{}) && msg.service != m.currentService() {
		return
	}
	delete(m.countLoads, msg.workerID)
	if m.changeCounts == nil {
		m.changeCounts = make(map[string]changeCount)
	}
	if msg.err != nil {
		m.changeCounts[msg.workerID] = changeCount{}
		return
	}

	m.changeCounts[msg.workerID] = countChanges(msg.data)
}

// rememberChangeCount keeps the counts of a full inspection, which the F10
// view loads on opening and again on R.
func (m *model) rememberChangeCount(workerID string, data core.WorktreeChanges) {
	if m.changeCounts == nil {
		m.changeCounts = make(map[string]changeCount)
	}

	m.changeCounts[workerID] = countChanges(data)
}
