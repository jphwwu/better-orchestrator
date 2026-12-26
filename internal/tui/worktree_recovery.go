package tui

import "github.com/jphwwu/better-orchestrator/internal/core"

func worktreeRecoveryLines(r *core.WorktreeRecovery, showAction bool) []string {
	if r == nil {
		return nil
	}
	var lines []string
	if r.Hold != "" {
		lines = append(lines, "Worktree held · "+oneLine(r.Hold))
	}
	if r.GitOperation != "" {
		lines = append(lines, oneLine(r.GitOperation))
	}
	if r.Head != "" {
		lines = append(lines, "Current HEAD "+oneLine(r.Head))
	}
	if r.WIPCommit != "" {
		text := "WIP " + oneLine(r.WIPCommit)
		switch r.WIPState {
		case "at_head":
			text += " · at HEAD"
		case "not_at_head":
			text += " · no longer at HEAD"
		}
		lines = append(lines, text)
	}
	if r.WIPEvidence != "" {
		lines = append(lines, "WIP evidence · "+oneLine(r.WIPEvidence))
	}
	if r.WIPMessage != "" {
		lines = append(lines, oneLine(r.WIPMessage))
	}
	if r.CommitCountReason != "" {
		lines = append(lines, "Request commit count · "+oneLine(r.CommitCountReason))
	}
	if showAction {
		lines = append(lines, "Next · "+oneLine(r.NextAction))
	}
	return lines
}
