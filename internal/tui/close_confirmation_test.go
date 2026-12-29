package tui

import (
	"errors"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestCloseNoticeDistinguishesUnconfirmedCleanupFromAKeptBranch(t *testing.T) {
	result := core.CloseResult{CleanupUnconfirmed: "Inspect before retrying"}
	if got := closedWorktreeNotice(result); got != " · Cleanup unconfirmed · Inspect before retrying" {
		t.Errorf("unknown checkout: %q", got)
	}
	result.WorktreeRemoved = true
	if got := closedWorktreeNotice(result); got != " · Worktree removed, branch unconfirmed · Inspect before retrying" {
		t.Errorf("unknown branch: %q", got)
	}
}

func TestSectionCloseWarnsWhenOnlyCleanupIsUnconfirmed(t *testing.T) {
	m := sectionCloseModel(120, 24, local.GroupByRun)
	service := &sectionCloseService{closeResults: map[string]core.CloseResult{
		"alpha": {CleanupUnconfirmed: "Inspect the checkout"},
		"beta":  {WorktreeRemoved: true, CleanupUnconfirmed: "Inspect the branch"},
	}}
	m, _ = openSectionClose(m, service)
	m = confirmWithService(t, m, service)
	find(t, m, "Cleanup unconfirmed (2) · Check git worktree list")
	find(t, m, "2 closed")
	find(t, m, "alpha · Inspect the checkout")
}

func TestBulkClosePreservesCleanupWarningAlongsideFailuresAndBusyWorkers(t *testing.T) {
	m := sectionCloseModel(160, 24, local.GroupByRun)
	m.data.Workers = append(m.data.Workers, closeTestWorker("gamma", "Gamma", "ready"), closeTestWorker("delta", "Delta", "ready"))
	service := &sectionCloseService{
		closeResults: map[string]core.CloseResult{
			"alpha": {WorktreeRemoved: true, CleanupUnconfirmed: "Inspect the branch"},
		},
		closeErrors: map[string]error{"beta": errors.New("could not save Beta")},
		busy:        map[string]bool{"gamma": true},
	}
	m.confirmBulkClose(service, closeFinishedWorkers)
	m = confirmWithService(t, m, service)
	find(t, m, "Cleanup unconfirmed (1) · Check git worktree list")
	find(t, m, "1 failed · 1 skipped (busy) · 2 closed")
	find(t, m, "could not save Beta")
	find(t, m, "alpha · Inspect the branch")
}
