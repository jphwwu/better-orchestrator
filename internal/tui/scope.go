package tui

import (
	"slices"
	"strconv"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// idleLimit is how long a worker may stay idle before a scoped view treats it
// as a leftover of an earlier run and hides it. The unscoped view still lists it.
const idleLimit = 12 * time.Hour

// scopeActive reports whether the TUI currently shows only one repository.
func (m model) scopeActive() bool {
	return m.scope != nil && !m.showAll
}

// scopeSnapshot returns the part of data that belongs to the scoped
// repository and how many idle workers of earlier runs it left out.
func (m model) scopeSnapshot(data core.Snapshot) (core.Snapshot, int) {
	if !m.scopeActive() {
		return data, 0
	}

	return scopedSnapshot(data, *m.scope, m.now())
}

// scopedSnapshot returns the part of data that belongs to scope and how many
// idle workers of earlier runs it left out. A reviewer belongs to the
// repository of the worker whose request it reviews.
func scopedSnapshot(data core.Snapshot, scope local.RepositoryScope, now time.Time) (core.Snapshot, int) {
	scoped := data
	scoped.Workers = nil
	hidden := 0
	for _, worker := range data.Workers {
		repository := worker
		if parent, ok := data.Requests[worker.ReviewOf]; ok {
			for _, writer := range data.Workers {
				if writer.ID == parent.WorkerID {
					repository = writer
					break
				}
			}
		}
		switch {
		case !scope.Contains(repository):
		case idleSinceEarlierRun(worker, data, now):
			hidden++
		default:
			scoped.Workers = append(scoped.Workers, worker)
		}
	}
	return scoped, hidden
}

// idleSinceEarlierRun reports whether the worker has been ready with nothing
// pending for longer than idleLimit. A worker that works, queues, asks for an
// approval or waits on an answer always stays visible.
func idleSinceEarlierRun(worker core.Worker, data core.Snapshot, now time.Time) bool {
	if worker.Status != "ready" {
		return false
	}

	var latest time.Time
	for _, id := range worker.RequestIDs {
		request := data.Requests[id]
		if request.FinishedAt.IsZero() {
			return false
		}
		if attention := slices.ContainsFunc(request.Approvals, func(a core.Approval) bool { return a.State == "pending" }); attention {
			return false
		}
		if request.FinishedAt.After(latest) {
			latest = request.FinishedAt
		}
	}
	return !latest.IsZero() && now.Sub(latest) > idleLimit
}

// scopeTabs applies the scope to every discovered session. A session without
// a matching worker or Claude subagents in the repository disappears, unless
// it is the one named at startup.
func (m model) scopeTabs(tabs []sessionTab) []sessionTab {
	if !m.scopeActive() {
		return tabs
	}

	var scoped []sessionTab
	for _, tab := range tabs {
		raw := tab.data
		tab.raw = &raw
		tab.data, tab.hidden = m.scopeSnapshot(raw)
		tab.subagents = slices.DeleteFunc(slices.Clone(tab.subagents), func(agent local.ClaudeSubagent) bool {
			return !m.scope.ContainsDirectory(agent.Directory)
		})
		if len(tab.data.Workers) == 0 && len(tab.subagents) == 0 && tab.info.ID != m.requested {
			continue
		}

		tab.workers, tab.working, tab.approvals = len(tab.data.Workers), 0, 0
		for _, worker := range tab.data.Workers {
			switch worker.Status {
			case "awaiting approval":
				tab.approvals++
			case "working", "queued":
				tab.working++
			}
		}
		scoped = append(scoped, tab)
	}
	return scoped
}

// scopeHeaderLabel states what the scope switch currently shows.
func (m model) scopeHeaderLabel() string {
	if !m.scopeActive() {
		return "all repositories"
	}

	label := m.scope.Name + " only"
	if m.hidden > 0 && !m.isNarrow() {
		label += " · " + strconv.Itoa(m.hidden) + " older hidden"
	}
	return label
}

// toggleScope switches between the scoped repository and all repositories.
func (m *model) toggleScope() {
	if m.scope == nil {
		return
	}

	m.showAll = !m.showAll
	m.closedWorkers = 0
	m.closedCount = closedWorkerCount{generation: m.closedCount.generation + 1}
	m.offset = 0
	m.updateSessions(m.scopeTabs(m.allTabs))
	if m.liveView != nil {
		m.applySnapshot(m.liveView.Data)
	} else if tab, ok := m.currentTab(); ok {
		m.applySnapshot(tab.snapshot())
	}
}

// scopeArchive keeps the archived workers that belong to the scoped repository.
func (m model) scopeArchive(workers []local.ArchivedWorker) []local.ArchivedWorker {
	if !m.scopeActive() {
		return workers
	}

	return slices.DeleteFunc(slices.Clone(workers), func(entry local.ArchivedWorker) bool {
		return !m.scope.Contains(entry.Worker)
	})
}
