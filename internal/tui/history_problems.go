package tui

import (
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// historyProblemsNotice names the workers and records the service could not
// restore at its start, or returns "" when it restored everything.
func historyProblemsNotice(problems []core.HistoryProblem) string {
	if len(problems) == 0 {
		return ""
	}
	names := make([]string, 0, len(problems))
	for _, problem := range problems {
		subject := problem.WorkerID
		if subject == "" {
			subject = strings.Join(problem.Files, ", ")
		}
		names = append(names, subject+" ("+oneLine(problem.Reason)+")")
	}
	return "Not restored: " + strings.Join(names, "; ") + " · files kept · see better-orchestrator doctor"
}
