package tui

import (
	"context"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const demoActionNotice = "Demo mode · action unavailable"

type demoSession struct {
	worktrees map[string]core.WorktreeChanges
}

// RunDemo opens the supervision terminal with an in-memory sample session.
func RunDemo(ctx context.Context) error {
	return runTerminal(newDemoModel(ctx))
}

func newDemoModel(ctx context.Context) model {
	now := time.Date(2026, 1, 15, 10, 0, 42, 0, time.UTC)
	exit := 0
	writer := core.Worker{
		ID: "worker_demo_docs", WorkerIdentity: core.WorkerIdentity{Name: "Quick start"},
		WorkerOwner: core.WorkerOwner{OwnerID: "demo-api", OwnerLabel: "Codex · acme-api"},
		Runtime:     core.RuntimeCodex, ModelSettings: codex.ModelSettings{Model: "gpt-6.2-sol", Effort: "medium"},
		Repository: "~/src/acme-api", Role: "writing", Status: "working", LatestActivity: "Reading README.md",
		LatestRequestID: "request_demo_docs", RequestIDs: []string{"request_demo_docs"},
		Worktree: &core.Worktree{Path: "~/src/acme-api-worktree", Branch: "better-orchestrator/demo-docs", BaseCommit: "45a9eb20"},
	}
	questioner := core.Worker{
		ID: "worker_demo_tests", WorkerIdentity: core.WorkerIdentity{Name: "Test scan"},
		WorkerOwner: core.WorkerOwner{OwnerID: "demo-tests", OwnerLabel: "Claude · acme-tests"},
		Runtime:     core.RuntimeClaudeCode, EffectiveModel: "sonnet",
		Repository: "~/src/acme-tests", Role: "read-only", Status: "awaiting answer",
		LatestRequestID: "request_demo_tests", RequestIDs: []string{"request_demo_tests"},
	}
	finished := core.Worker{
		ID: "worker_demo_web", WorkerIdentity: core.WorkerIdentity{Name: "Docs update"},
		WorkerOwner: core.WorkerOwner{OwnerID: "demo-web", OwnerLabel: "OpenCode · acme-web"},
		Runtime:     core.RuntimeOpenCode, Repository: "~/src/acme-web", Role: "writing", Status: "ready",
		LatestRequestID: "request_demo_web", RequestIDs: []string{"request_demo_web"},
		Worktree: &core.Worktree{Path: "~/src/acme-web-worktree", Branch: "better-orchestrator/demo-web", BaseCommit: "62cf59e1"},
	}

	data := core.Snapshot{
		Workers: []core.Worker{writer, questioner, finished},
		Requests: map[string]core.Request{
			writer.LatestRequestID: {
				Receipt: core.Receipt{WorkerID: writer.ID, RequestID: writer.LatestRequestID},
				Task:    "Add a Quick Start section to README.md. Explain how to run the API locally.",
				Sender:  core.Coordinator, Status: "working", StartedAt: now.Add(-42 * time.Second),
				ToolGroups: []core.ToolGroup{
					{TurnID: "turn_demo", ItemID: "read", Kind: "exec", Call: "sed -n '1,80p' README.md",
						Output: "# Acme API\n\nA small API for tracking shipments.", Status: "completed", ExitCode: &exit},
				},
			},
			questioner.LatestRequestID: {
				Receipt: core.Receipt{WorkerID: questioner.ID, RequestID: questioner.LatestRequestID},
				Task:    "Review the Quick Start examples for clarity.",
				Sender:  core.Coordinator, Status: "working", StartedAt: now.Add(-36 * time.Second),
				Questions: []core.Question{{
					ID: "question_demo", State: "pending", RequestedAt: now.Add(-4 * time.Second),
					Prompts: []worker.QuestionPrompt{{
						ID: "example", Question: "Which command should the Quick Start show?",
						Options: []worker.QuestionOption{
							{Label: "Start the API", Description: "Show how to run it locally."},
							{Label: "Run the tests", Description: "Show how to check the checkout."},
						},
					}},
				}},
			},
			finished.LatestRequestID: {
				Receipt: core.Receipt{WorkerID: finished.ID, RequestID: finished.LatestRequestID},
				Task:    "Add a local startup command to the Quick Start and commit the documentation.",
				Sender:  core.Coordinator, Status: "completed", StartedAt: now.Add(-29 * time.Second), FinishedAt: now.Add(-8 * time.Second),
				Reply: "Added a **Quick Start** section to README.md with a local startup command.\n\nCommitted the change on the worker branch.",
				Check: &core.CheckRun{Status: "passed", Commands: []core.CheckCommandResult{{Command: "grep -q 'Quick Start' README.md", DurationMS: 100}}},
			},
		},
	}
	worktrees := map[string]core.WorktreeChanges{
		writer.ID: {Path: writer.Worktree.Path, Branch: writer.Worktree.Branch, BaseCommit: writer.Worktree.BaseCommit},
		finished.ID: {
			Path: finished.Worktree.Path, Branch: finished.Worktree.Branch, BaseCommit: finished.Worktree.BaseCommit,
			Committed: core.ChangeSet{Files: []string{"README.md"}, Patch: "+## Quick Start\n+\n+Run the app with `go run ./cmd/web`.\n"},
		},
	}

	m := newTerminalModel(ctx)
	m.demo = &demoSession{worktrees: worktrees}
	m.discovered = true
	m.clock = func() time.Time { return now }
	m.sessions = []sessionTab{
		{info: local.SessionInfo{ID: "demo", Label: "Demo"}, data: data},
		demoApprovalTab(now),
	}
	m.switchSession("demo")
	m.changeCounts = map[string]changeCount{
		writer.ID: countChanges(worktrees[writer.ID]), finished.ID: countChanges(worktrees[finished.ID]),
	}
	focus := toolGroupKey{workerID: writer.ID, requestID: writer.LatestRequestID, turnID: "turn_demo", itemID: "read"}
	m.focusedGroups[writer.ID], m.expandedGroups[focus] = focus, true

	return m
}

func demoApprovalTab(now time.Time) sessionTab {
	writer := core.Worker{
		ID: "worker_demo_ci", WorkerIdentity: core.WorkerIdentity{Name: "Release check"},
		Runtime: core.RuntimeCodex, Repository: "~/src/acme-ci", Role: "writing", Status: "awaiting approval",
		StartPolicy:     worker.StartPolicy{AskApprovals: true},
		LatestRequestID: "request_demo_ci", RequestIDs: []string{"request_demo_ci"},
	}

	return sessionTab{
		info: local.SessionInfo{ID: "demo-approval", Label: "Approvals"},
		data: core.Snapshot{
			Workers: []core.Worker{writer},
			Requests: map[string]core.Request{writer.LatestRequestID: {
				Receipt: core.Receipt{WorkerID: writer.ID, RequestID: writer.LatestRequestID},
				Task:    "Check the release notes.", Sender: core.Coordinator, Status: "working", StartedAt: now.Add(-21 * time.Second),
				Approvals: []core.Approval{{
					ID: "approval_demo", Sequence: 1, RequestedAt: now.Add(-3 * time.Second), State: "pending",
					Operation: runtime.Operation{Kind: "command", Command: "curl -fsS https://example.com/schema.json", Cwd: "~/src/acme-ci",
						Purpose: "Fetch the sample schema for the release check.", Rights: "Network access for one command."},
				}},
			}},
		},
	}
}

func demoNeedsService(action string) bool {
	switch action {
	case "archive", "cancel", "cleanup", "dismiss-finding", "close-worker", "close-failed", "close-finished", "model-picker", "rename", "retry",
		"answer-question", "decline-question",
		core.DecisionAllow, core.DecisionDeny, core.DecisionAllowForWorker, core.DecisionTrustRepository:
		return true
	}

	return false
}
