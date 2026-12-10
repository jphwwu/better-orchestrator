package tui

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestHeaderNamesAWorkerTheServiceCouldNotRestore(t *testing.T) {
	m := testModel(160, 30)
	m.data.HistoryProblems = []core.HistoryProblem{{WorkerID: "worker_SETASIDE", Files: []string{"request_A.json"}, Reason: "worker role and checkout disagree"}}

	find(t, m, "Not restored: worker_SETASIDE (worker role and checkout disagree)")
	find(t, m, "better-orchestrator doctor")
}

func TestHeaderNamesARecordTheServiceSkipped(t *testing.T) {
	m := testModel(160, 30)
	m.data.HistoryProblems = []core.HistoryProblem{{Files: []string{"request_BROKEN.json"}, Reason: "invalid JSON"}}

	find(t, m, "Not restored: request_BROKEN.json (invalid JSON)")
}
