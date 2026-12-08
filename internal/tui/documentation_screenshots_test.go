package tui

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
	"github.com/muesli/termenv"
)

var updateScreenshots = flag.Bool("update-screenshots", false, "regenerate the documentation SVGs")

func TestDocumentationScreenshots(t *testing.T) {
	const imageDir = "../../docs/images"

	t.Setenv("BETTER_ORCHESTRATOR_BACKGROUND", "")
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })

	if *updateScreenshots {
		if err := os.MkdirAll(imageDir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	watch := screenshotDemo()
	answer := screenshotQuestion(screenshotDemo())
	result := screenshotResult(screenshotDemo())
	help := screenshotDemo()
	help.help = &keyHelp{}

	for _, shot := range []struct {
		file, title string
		model       model
	}{
		{"watch.svg", "Better Orchestrator watching a worker", watch},
		{"answer.svg", "Better Orchestrator showing a worker question", answer},
		{"result.svg", "Better Orchestrator showing a worker reply", result},
		{"keys.svg", "Better Orchestrator keyboard help", help},
	} {
		t.Run(shot.file, func(t *testing.T) {
			rendered, err := screenSVG(shot.title, shot.model)
			if err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(imageDir, shot.file)
			if *updateScreenshots {
				if err := os.WriteFile(path, rendered, 0644); err != nil {
					t.Fatal(err)
				}
				return
			}

			committed, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(committed, rendered) {
				t.Fatalf("%s is missing or out of date (%v). Regenerate it with the command in docs/screenshots.md.", path, err)
			}
		})
	}
}

func screenshotDemo() model {
	started := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	now := started.Add(42 * time.Second)
	exit := 0
	writer := core.Worker{
		ID: "worker_demo_docs", WorkerIdentity: core.WorkerIdentity{Name: "Quick start"},
		WorkerOwner: core.WorkerOwner{OwnerID: "demo", OwnerLabel: "Codex · acme-api"},
		Runtime:     core.RuntimeCodex, ModelSettings: codex.ModelSettings{Model: "gpt-6.2-sol", Effort: "medium"},
		Repository: "~/src/acme-api", Role: "writing", Status: "working", LatestActivity: "Reading README.md",
		LatestRequestID: "request_demo_docs", RequestIDs: []string{"request_demo_docs"},
		Worktree: &core.Worktree{Path: "~/worktrees/acme-api-quick-start", Branch: "better-orchestrator/demo-docs"},
	}
	request := core.Request{
		Receipt: core.Receipt{WorkerID: writer.ID, RequestID: writer.LatestRequestID},
		Task:    "Add a Quick Start section to README.md. Ask which example command to show, then commit your changes.",
		Sender:  core.Coordinator, Status: "working", StartedAt: started,
		ToolGroups: []core.ToolGroup{
			{TurnID: "turn_demo", ItemID: "read", Kind: "exec", Call: "sed -n '1,80p' README.md",
				Output: "# Acme API\n\nA small API for tracking shipments.", Status: "completed", ExitCode: &exit},
		},
	}
	data := core.Snapshot{
		Workers: []core.Worker{
			writer,
			{ID: "worker_demo_tests", WorkerIdentity: core.WorkerIdentity{Name: "Test scan"},
				WorkerOwner: writer.WorkerOwner, Runtime: core.RuntimeClaudeCode, EffectiveModel: "sonnet",
				Repository: writer.Repository, Role: "read-only", Status: "working", LatestActivity: "Reading tests"},
			{ID: "worker_demo_config", WorkerIdentity: core.WorkerIdentity{Name: "Config audit"},
				Runtime: core.RuntimeOpenCode, Repository: "~/src/acme-web", Role: "read-only", Status: "ready"},
		},
		Requests: map[string]core.Request{request.RequestID: request},
	}
	focus := toolGroupKey{workerID: writer.ID, turnID: "turn_demo", itemID: "read"}

	return model{
		width: 102, height: 23, keys: notationFor("darwin"), discovered: true,
		settings: &local.TUISettings{Theme: local.ThemeMidnight, WorkerGrouping: local.GroupByConversation},
		clock:    func() time.Time { return now },
		current:  local.SharedSessionID, data: data,
		sessions: []sessionTab{
			{info: local.SessionInfo{ID: local.SharedSessionID, Label: "shared"}, data: data},
			{info: local.SessionInfo{ID: "demo-web", Label: "acme-web"}},
		},
		changeCounts:   map[string]changeCount{writer.ID: {known: true}},
		focusedGroups:  map[string]toolGroupKey{writer.ID: focus},
		expandedGroups: map[toolGroupKey]bool{focus: true},
	}
}

func screenshotQuestion(m model) model {
	writer := &m.data.Workers[0]
	writer.Status, writer.LatestActivity = "awaiting answer", ""
	request := m.data.Requests[writer.LatestRequestID]
	question := core.Question{
		ID: "question_demo", State: "pending", RequestedAt: m.now().Add(-4 * time.Second),
		Prompts: []worker.QuestionPrompt{{
			ID: "example", Question: "Which command should the Quick Start show?",
			Options: []worker.QuestionOption{
				{Label: "Start the API", Description: "Show how to run it locally."},
				{Label: "Run the tests", Description: "Show how to check the checkout."},
			},
		}},
	}
	request.Questions = []core.Question{question}
	m.data.Requests[request.RequestID] = request
	m.openQuestion(request.RequestID, question.ID)
	m.height = 15

	return m
}

func screenshotResult(m model) model {
	writer := &m.data.Workers[0]
	writer.Status, writer.LatestActivity = "ready", ""
	request := m.data.Requests[writer.LatestRequestID]
	request.Status, request.FinishedAt = "completed", m.now()
	request.Reply = "Added a **Quick Start** section to README.md with a local startup command.\n\nCommitted the change on the worker branch."
	m.data.Requests[request.RequestID] = request
	m.changeCounts[writer.ID] = changeCount{known: true, changed: 1}
	m.expandedGroups = nil
	m.focusedGroups = nil

	return m
}
