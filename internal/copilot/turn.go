package copilot

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// readOnlyRule is added to a read-only worker's charter: Copilot ends the
// whole turn when the service refuses an operation (measured), so the model
// gets no second chance within the request.
const readOnlyRule = "Copilot CLI ends your turn when Better Orchestrator refuses an operation, and this read-only worker's " +
	"edits and commands that Copilot asks permission for are always refused. Do not try edits or commands that change anything; " +
	"read and report instead."

// readOnlyRefusal is the reason a read-only worker's permission request is
// refused.
const readOnlyRefusal = "a read-only Copilot CLI worker is refused every operation that needs a permission"

// repeatedCommandRefusal is the reason the second request for one command is
// refused.
const repeatedCommandRefusal = "Copilot CLI asked again for a command it already had an answer for, which can mean it would run outside the sandbox"

// refusal is one operation the service refused during a turn.
type refusal struct{ operation, reason string }

// sessionEventMethod carries the Copilot session events initialize
// subscribed.
const sessionEventMethod = "github.com/copilot/sessionEvent"

// promptUsage is the usage of a session/prompt answer.
type promptUsage struct {
	TotalTokens       int64 `json:"totalTokens"`
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	ThoughtTokens     int64 `json:"thoughtTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
}

// counts returns the usage as Codex counts it: input includes the cache and
// output includes the reasoning.
func (u promptUsage) counts() worker.TokenCounts {
	return worker.TokenCounts{
		TotalTokens:           u.TotalTokens,
		InputTokens:           u.InputTokens + u.CachedReadTokens + u.CachedWriteTokens,
		CachedInputTokens:     u.CachedReadTokens,
		CacheWriteInputTokens: u.CachedWriteTokens,
		OutputTokens:          u.OutputTokens + u.ThoughtTokens,
		ReasoningOutputTokens: u.ThoughtTokens,
	}
}

// prompt is the text of a request's prompt: the first prompt of a session
// carries the charter and the history excerpts in front of the task.
func (s *Session) prompt(task string) string {
	if s.prefix == "" {
		return task
	}
	return s.prefix + "\n\nNew request:\n" + task
}

// sessionPrefix is the charter and, for a fresh session of a worker with
// earlier requests, their excerpts.
func sessionPrefix(d worker.Descriptor, checkout, history string) string {
	charter := d.Charter(checkout)
	if d.Role != worker.Writing {
		charter += "\n\n" + readOnlyRule
	}
	if strings.TrimSpace(history) == "" {
		return charter
	}
	return charter + "\n\n" + strings.TrimRight(history, "\n")
}

// reply is the streamed text, followed by the operations the service
// refused, so the coordinating agent learns what was not done and why.
func (t *turn) reply() string {
	text := t.text.String()
	if len(t.refused) == 0 {
		return text
	}
	var notes strings.Builder
	for _, refused := range t.refused {
		fmt.Fprintf(&notes, "\nBetter Orchestrator refused %s: %s, and Copilot CLI ended the turn.", refused.operation, refused.reason)
	}
	return strings.TrimLeft(strings.TrimRight(text, "\n")+"\n"+notes.String(), "\n")
}

// reportUsage hands the prompt's tokens to the request's cost record. final
// says the request completed with them; otherwise they are partial.
func (t *turn) reportUsage(usage *promptUsage, final bool) {
	if usage == nil || t.req.ObserveRequestUsage == nil {
		return
	}
	t.req.ObserveRequestUsage(worker.RequestUsage{Tokens: usage.counts(), HasTokens: true, Final: final})
	if t.req.ObserveUsage != nil {
		counts := usage.counts()
		t.req.ObserveUsage(worker.UsageUpdate{Latest: &counts, Increase: counts})
	}
}

// reportFinal tells the request's cost record that the request completed
// with the tokens reported so far.
func (t *turn) reportFinal() {
	if t.req.ObserveRequestUsage != nil {
		t.req.ObserveRequestUsage(worker.RequestUsage{Final: true})
	}
}

// handle maps one message of the turn. Every message counts as a sign of
// life, subagent events (params.agentId) included.
func (t *turn) handle(event message) {
	if t.req.ObserveEvent != nil {
		t.req.ObserveEvent()
	}
	switch event.Method {
	case "session/update":
		t.update(event.Params)
	case sessionEventMethod:
		t.sessionEvent(event.Params)
	case "session/request_permission":
		if t.isCanceled() {
			// ACP asks the client to answer what a canceled prompt still
			// asks as cancelled; nothing runs.
			_ = t.session.conn.answer(event.ID, object{"outcome": object{"outcome": "cancelled"}})
			return
		}
		t.answerPermission(event)
	case "elicitation/create":
		if t.isCanceled() {
			_ = t.session.conn.answer(event.ID, object{"action": "cancel"})
			return
		}
		// Better Orchestrator does not offer Copilot's forms yet (ticket 06).
		_ = t.session.conn.refuse(event.ID, -32601, "unsupported client operation")
	default:
		if len(event.ID) != 0 && event.Method != "" {
			_ = t.session.conn.refuse(event.ID, -32601, "unsupported client operation")
		}
	}
}

type toolUpdate struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content"`
	ToolCallID    string          `json:"toolCallId"`
	Title         string          `json:"title"`
	Kind          string          `json:"kind"`
	Status        string          `json:"status"`
	RawInput      struct {
		Command  string `json:"command"`
		FileName string `json:"fileName"`
		Path     string `json:"path"`
	} `json:"rawInput"`
	Used int64 `json:"used"`
	Size int64 `json:"size"`
}

func (t *turn) update(raw json.RawMessage) {
	var event struct {
		SessionID string     `json:"sessionId"`
		Update    toolUpdate `json:"update"`
	}
	if !decode(raw, &event) || event.SessionID != t.session.sessionID {
		return
	}

	update := event.Update
	switch update.SessionUpdate {
	case "agent_message_chunk":
		var block struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if decode(update.Content, &block) && block.Type == "text" {
			if t.separate && t.text.Len() != 0 {
				t.text.WriteString("\n\n")
			}
			t.separate = false
			t.text.WriteString(block.Text)
			if t.req.ObserveReply != nil {
				t.req.ObserveReply(t.text.String())
			}
		}
	case "tool_call", "tool_call_update":
		t.tool(update)
	case "usage_update":
		if update.Used > 0 && update.Size > 0 && t.req.ObserveUsage != nil {
			t.req.ObserveUsage(worker.UsageUpdate{Latest: &worker.TokenCounts{TotalTokens: update.Used}, ContextWindow: update.Size})
		}
	}
}

// tool maps a tool call: pending until completed or failed, so a running
// tool pauses the silence clock.
func (t *turn) tool(update toolUpdate) {
	if update.ToolCallID == "" || t.req.ObserveTool == nil {
		return
	}
	kind, call := toolKind(update.Kind), update.Title
	if update.RawInput.Command != "" {
		call = update.RawInput.Command
	}
	status := ""
	switch update.Status {
	case "pending", "in_progress":
		status = "running"
	case "completed", "failed":
		status = update.Status
	}
	var output *string
	if text := toolText(update.Content); text != "" {
		output = &text
	}
	activity := ""
	if call != "" && status == "running" {
		activity = "Running " + call
	}
	t.req.ObserveTool(runtime.ToolUpdate{
		TurnID: t.id, ItemID: update.ToolCallID, Kind: kind, Call: call, Status: status, Output: output, Activity: activity,
	})
}

// toolKind maps ACP's tool kinds onto the kinds of the request's steps.
func toolKind(kind string) string {
	switch kind {
	case "execute":
		return "exec"
	case "":
		return "tool"
	default:
		return kind
	}
}

// toolText is the text content of a tool call update.
func toolText(raw json.RawMessage) string {
	var blocks []struct {
		Type    string `json:"type"`
		Content *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if !decode(raw, &blocks) {
		return ""
	}
	var text []string
	for _, block := range blocks {
		if block.Content != nil && block.Content.Type == "text" {
			text = append(text, block.Content.Text)
		}
	}
	return strings.Join(text, "\n")
}

// sessionEvent reads the Copilot events the turn needs: an error fails the
// request, a model call names the model Copilot took (for auto), and a
// user.message confirms a message sent now.
func (t *turn) sessionEvent(raw json.RawMessage) {
	var event struct {
		SessionID string `json:"sessionId"`
		Type      string `json:"type"`
		Data      struct {
			Message string `json:"message"`
			Model   string `json:"model"`
			// Content is the text of a user.message (assumed: the source
			// records the event, not its fields; ticket 09 checks it).
			Content string `json:"content"`
		} `json:"data"`
	}
	if !decode(raw, &event) || event.SessionID != t.session.sessionID {
		return
	}
	switch event.Type {
	case "session.error":
		t.sessionError = strings.TrimSpace(event.Data.Message)
		if t.sessionError == "" {
			t.sessionError = "the session reported an error without a message"
		}
	case "user.message":
		t.userMessage(event.Data.Content)
	case "model.call_start":
		if model := event.Data.Model; model != "" && model != t.model {
			t.model = model
			if t.req.ObserveModel != nil {
				t.req.ObserveModel(model)
			}
		}
	}
}

// pathAccessTitle is the title of the request Copilot sends before a tool or
// a command reads or writes outside the checkout, also for a path the
// sandbox policy opens (measured). It covers the path alone: a command or an
// edit that needs a permission still asks for its own.
const pathAccessTitle = "Access paths outside trusted directories"

// permission decides a permission request and returns why it is refused, or
// "" when it is allowed.
func (s *Session) permission(tool toolUpdate) string {
	if tool.Kind == "execute" {
		// Under a policy Copilot cannot apply it asks for the same command a
		// second time, with the same ID and nothing else to tell the two
		// apart, and runs it outside the sandbox when allowed (measured). So
		// one command gets one answer, whatever the first one was.
		if s.askedCommands[tool.ToolCallID] {
			return repeatedCommandRefusal
		}
		s.askedCommands[tool.ToolCallID] = true
	}
	if tool.Kind == "read" && tool.Title == pathAccessTitle && s.readablePaths(tool.RawInput.Path) {
		return ""
	}
	return readOnlyRefusal
}

// readablePaths reports whether the sandbox opens every path of a path
// access request, which lists several separated by commas. A path that itself
// contains the separator is refused, unless its parts are readable too.
func (s *Session) readablePaths(list string) bool {
	for _, path := range strings.Split(list, ", ") {
		canonical, err := sandbox.CanonicalPath(path)
		if err != nil || !s.policy.readable(canonical) {
			return false
		}
	}
	return true
}

// answerPermission answers a permission request and records which operation
// was refused. Copilot ends the turn after a refusal.
func (t *turn) answerPermission(event message) {
	var request struct {
		SessionID string     `json:"sessionId"`
		ToolCall  toolUpdate `json:"toolCall"`
		Options   []struct {
			Kind string `json:"kind"`
			ID   string `json:"optionId"`
		} `json:"options"`
	}
	_ = decode(event.Params, &request)
	reason, kind := t.session.permission(request.ToolCall), "allow_once"
	if reason != "" {
		kind = "reject_once"
	}
	outcome := object{"outcome": "cancelled"}
	for _, option := range request.Options {
		if option.Kind == kind {
			outcome = object{"outcome": "selected", "optionId": option.ID}
		}
	}
	if reason == "" {
		_ = t.session.conn.answer(event.ID, object{"outcome": outcome})
		return
	}

	tool := request.ToolCall
	operation := tool.RawInput.Command
	switch {
	case operation != "":
		operation = "the command " + quote(operation)
	case tool.RawInput.FileName != "":
		operation = "an edit of " + quote(tool.RawInput.FileName)
	case tool.RawInput.Path != "":
		operation = "access to " + quote(tool.RawInput.Path)
	case tool.Title != "":
		operation = "the tool " + quote(tool.Title)
	default:
		operation = "an operation"
	}
	t.refused = append(t.refused, refusal{operation, reason})
	if t.req.ObserveTool != nil && tool.ToolCallID != "" {
		call := tool.RawInput.Command
		if call == "" {
			call = tool.RawInput.FileName
		}
		if call == "" {
			call = tool.Title
		}
		t.req.ObserveTool(runtime.ToolUpdate{
			TurnID: t.id, ItemID: tool.ToolCallID, Kind: toolKind(tool.Kind), Call: call, Status: "declined", Refusal: reason,
		})
	}
	_ = t.session.conn.answer(event.ID, object{"outcome": outcome})
}

func quote(text string) string { return "`" + strings.ReplaceAll(text, "`", "'") + "`" }
