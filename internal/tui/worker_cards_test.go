package tui

import (
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerCardBorderNeverExceedsTheCardWidth(t *testing.T) {
	worker := core.Worker{Role: "writing", StartPolicy: worker.StartPolicy{AskApprovals: true}}
	for width := 6; width <= 30; width++ {
		card := themes[0].workerCard(worker, cardInfo{state: stateReady, word: "ready", branch: "worker_X3UH", counts: changeCount{changed: 1, untracked: 2, known: true}}, width, false, "")
		for row, line := range card {
			if got := lipgloss.Width(line); got != width {
				t.Errorf("width %d: row %d is %d columns wide", width, row, got)
			}
		}
	}
}
