package codex

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// ToolUpdate describes a change to a single App Server item within its turn.
type ToolUpdate = runtime.ToolUpdate

type toolItem struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Text           string `json:"text"`
	Status         string `json:"status"`
	Command        string `json:"command"`
	Cwd            string `json:"cwd"`
	CommandActions []struct {
		Command string `json:"command"`
	} `json:"commandActions"`
	ExitCode         *int            `json:"exitCode"`
	AggregatedOutput *string         `json:"aggregatedOutput"`
	Tool             string          `json:"tool"`
	Server           string          `json:"server"`
	Namespace        string          `json:"namespace"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Error            json.RawMessage `json:"error"`
	ContentItems     json.RawMessage `json:"contentItems"`
	Changes          json.RawMessage `json:"changes"`
	Query            string          `json:"query"`
	Results          json.RawMessage `json:"results"`
	Path             string          `json:"path"`
	RevisedPrompt    string          `json:"revisedPrompt"`
	SavedPath        string          `json:"savedPath"`
	Failure          json.RawMessage `json:"failure"`
	Prompt           string          `json:"prompt"`
	AgentsStates     json.RawMessage `json:"agentsStates"`

	ReasoningSummary json.RawMessage `json:"summary"`
	ReasoningContent json.RawMessage `json:"content"`
}

func (item toolItem) update(turnID string, completed bool) (ToolUpdate, bool) {
	update := ToolUpdate{TurnID: turnID, ItemID: item.ID, Status: item.Status, ExitCode: item.ExitCode}
	var detail string

	switch item.Type {
	case "commandExecution":
		update.Kind, detail = "exec", item.Command
		if len(item.CommandActions) == 1 && item.CommandActions[0].Command != "" {
			// A summarized action is useful in a narrow terminal. Only the
			// complete invocation can establish what the exit code means.
			detail = item.CommandActions[0].Command
			if item.Command != "" && !sameInvocation(item.Command, detail) {
				update.FullCommand = item.Command
			}
		}
		update.Directory = item.Cwd
		update.Output = item.AggregatedOutput
	case "fileChange":
		update.Kind, detail = "edit files", ""
		update.Output = rawOutput(item.Changes)
	case "mcpToolCall":
		update.Kind, detail = "MCP tool", strings.Trim(strings.Join([]string{item.Server, item.Tool}, "/"), "/")
		update.MCPServer = item.Server
		update.Call = joinCall(detail, string(item.Arguments))
		update.Output = rawOutput(item.Result, item.Error)
	case "dynamicToolCall":
		update.Kind, detail = "tool", strings.Trim(strings.Join([]string{item.Namespace, item.Tool}, "/"), "/")
		update.Call = joinCall(detail, string(item.Arguments))
		update.Output = rawOutput(item.ContentItems)
		var arguments struct{ Command string }
		if item.Namespace == "" && (item.Tool == worktreeGitToolName || item.Tool == simulatorTestToolName) &&
			json.Unmarshal(item.Arguments, &arguments) == nil {
			// The service runs a command for the worker; the history shows it as one.
			update.Kind, detail, update.Call = "exec", arguments.Command, arguments.Command
			// A simulator test took its heavy-command slot already.
			update.OwnHeavySlot = item.Tool == simulatorTestToolName
		}
	case "collabAgentToolCall":
		update.Kind, detail = "agent tool", item.Tool
		update.Call = joinCall(detail, item.Prompt)
		update.Output = rawOutput(item.AgentsStates)
	case "webSearch":
		update.Kind, detail = "web search", item.Query
		update.Output = rawOutput(item.Results)
	case "imageView":
		update.Kind, detail = "view image", item.Path
	case "imageGeneration":
		update.Kind, detail = "generate image", item.RevisedPrompt
		update.Output = rawOutput(item.Failure)
		if item.SavedPath != "" {
			update.Output = &item.SavedPath
		}
	case "sleep":
		update.Kind = "sleep"
	default:
		return ToolUpdate{}, false
	}

	if update.Call == "" {
		update.Call = detail
	}

	update.Activity = "working"
	if strings.TrimSpace(detail) != "" {
		update.Activity = "Running " + detail
	}

	switch {
	case !completed || update.Status == "inProgress":
		update.Status = "running"
	case update.Status == "":
		update.Status = "completed"
	}

	return update, update.ItemID != ""
}

func joinCall(name, details string) string {
	return strings.TrimSpace(name + " " + details)
}

func rawOutput(values ...json.RawMessage) *string {
	for _, value := range values {
		if len(value) > 0 && string(value) != "null" {
			output := string(value)
			return &output
		}
	}

	return nil
}

func sameInvocation(command, action string) bool {
	if command == action {
		return true
	}

	shell, args, _ := strings.Cut(command, " ")
	switch filepath.Base(shell) {
	case "sh", "bash", "zsh":
		return !strings.Contains(action, "'") && (args == "-c '"+action+"'" || args == "-lc '"+action+"'")
	}
	return false
}

// brokerRun is the result of a command Better Orchestrator ran itself.
type brokerRun struct {
	output   string
	exitCode int
}

func (t *turnResult) recordBrokered(itemID, output string, exitCode int) {
	if t == nil || itemID == "" {
		return
	}
	t.ownMu.Lock()
	defer t.ownMu.Unlock()
	if t.brokered == nil {
		t.brokered = make(map[string]brokerRun)
	}
	t.brokered[itemID] = brokerRun{output: output, exitCode: exitCode}
}

func (t *turnResult) recordRefusal(itemID, reason string) {
	if t == nil || itemID == "" {
		return
	}
	t.ownMu.Lock()
	defer t.ownMu.Unlock()
	if t.refused == nil {
		t.refused = make(map[string]string)
	}
	t.refused[itemID] = reason
}

// applyOwnAnswer adds what Better Orchestrator did instead of Codex to the
// update of an item: the reason for a command it refused, and the result of
// a command it ran itself, which Codex reports as declined.
func (t *turnResult) applyOwnAnswer(update *ToolUpdate) {
	t.ownMu.Lock()
	defer t.ownMu.Unlock()
	update.Refusal = t.refused[update.ItemID]
	run, ok := t.brokered[update.ItemID]
	if !ok || update.Status == "running" {
		return
	}

	exitCode, output := run.exitCode, run.output
	update.Status, update.ExitCode, update.Output = "completed", &exitCode, &output
	if exitCode != 0 {
		update.Status = "failed"
	}
}
