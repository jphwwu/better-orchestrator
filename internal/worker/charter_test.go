package worker

import (
	"strings"
	"testing"
)

func TestWritingWorkerCharterIdentifiesItsCheckoutAndPreservesBranchRules(t *testing.T) {
	worker := Descriptor{Role: Writing, Repository: "/source", Branch: "better-orchestrator/worker_abc"}
	text := worker.Charter("/worktree")

	for _, want := range []string{
		"You are a writing Better Orchestrator worker.",
		"Repository: /source",
		"dedicated Git worktree \"/worktree\"",
		"better-orchestrator/worker_abc",
		"Your final reply to each request goes back to the coordinating agent.",
		"You do not need to run any Better Orchestrator command to report your results.",
		"Never create, rename or switch to another branch",
		"AGENTS.md",
		"never merge or rebase branches",
		"never push to a remote",
		"never remove the worktree or runtime files",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("charter lacks %q:\n%s", want, text)
		}
	}
}

func TestWorkerCharterExplainsWhatToReportWhenApprovalsAreDisabled(t *testing.T) {
	const instruction = "report the blocked step in your reply"
	for _, worker := range []Descriptor{
		{Role: ReadOnly, AskApprovals: true},
		{Role: Writing},
		{Role: Writing, AskApprovals: true},
	} {
		want := worker.Role == ReadOnly || !worker.AskApprovals
		if charter := worker.Charter("/worktree"); strings.Contains(charter, instruction) != want {
			t.Errorf("%s worker with opt-in %t has unexpected approval instructions:\n%s", worker.Role, worker.AskApprovals, charter)
		}
	}
}
