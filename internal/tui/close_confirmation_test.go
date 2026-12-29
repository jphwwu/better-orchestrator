package tui

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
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
