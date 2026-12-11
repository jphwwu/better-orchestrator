package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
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

// turn maps what Copilot streams during one prompt onto the request.
type turn struct {
	session *Session
	req     worker.Request
	id      string

	text strings.Builder
	// refused names the operations refused during the turn, for the reply.
	refused []string
	// sessionError is the message of a session.error event.
	sessionError string
	// model is the model Copilot reported for the last model call.
	model string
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

// run sends the request's prompt and maps the turn until Copilot answers,
// the request is canceled or the process ends. A cancel ends the process at
// once; ticket 05 keeps the session instead.
func (s *Session) run(req worker.Request) (string, error) {
	t := &turn{session: s, req: req, id: req.RequestID}
	params := object{"sessionId": s.sessionID, "prompt": []object{{"type": "text", "text": s.prompt(req.Task)}}}
	s.prefix = ""

	var answer struct {
		StopReason string       `json:"stopReason"`
		Usage      *promptUsage `json:"usage"`
	}
	req.PromptSent()
	err := s.conn.call(req.Cancel, "session/prompt", params, &answer, t.handle)
	canceled := req.Cancel.Err() != nil
	if canceled {
		s.conn.kill()
	}
	t.reportUsage(answer.Usage, err == nil && !canceled && answer.StopReason == "end_turn" && t.sessionError == "")

	reply := t.reply()
	switch {
	case canceled:
		return reply, nil
	case errors.Is(err, errDisconnected):
		return reply, fmt.Errorf("the Copilot CLI process ended during the request (%s); the next request starts a new process", s.conn.exitReasonAfterExit())
	case err != nil:
		return reply, fmt.Errorf("the Copilot CLI failed the prompt: %w", err)
	case t.sessionError != "":
		return reply, fmt.Errorf("the Copilot CLI reported an error: %s", t.sessionError)
	}

	switch answer.StopReason {
	case "end_turn":
		return reply, nil
	case "refusal":
		return reply, errors.New("the Copilot CLI refused the request")
	case "max_tokens", "max_turn_requests":
		return reply, errors.New("the Copilot CLI reached its turn limit; send a follow-up to continue")
	default:
		return reply, fmt.Errorf("the Copilot CLI ended the request with stop reason %q", answer.StopReason)
	}
}

// reply is the streamed text, followed by the operations the service
// refused, so the coordinating agent learns what was not done and why.
func (t *turn) reply() string {
	text := t.text.String()
	if len(t.refused) == 0 {
		return text
	}
	var notes strings.Builder
	for _, operation := range t.refused {
		fmt.Fprintf(&notes, "\nBetter Orchestrator refused %s: %s, and Copilot CLI ended the turn.", operation, readOnlyRefusal)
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
		t.refusePermission(event)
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
// request, and a model call names the model Copilot took (for auto).
func (t *turn) sessionEvent(raw json.RawMessage) {
	var event struct {
		SessionID string `json:"sessionId"`
		Type      string `json:"type"`
		Data      struct {
			Message string `json:"message"`
			Model   string `json:"model"`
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
	case "model.call_start":
		if model := event.Data.Model; model != "" && model != t.model {
			t.model = model
			if t.req.ObserveModel != nil {
				t.req.ObserveModel(model)
			}
		}
	}
}

// refusePermission answers a permission request of a read-only worker with
// reject_once and records which operation was refused. Copilot then ends
// the turn.
func (t *turn) refusePermission(event message) {
	var request struct {
		SessionID string     `json:"sessionId"`
		ToolCall  toolUpdate `json:"toolCall"`
		Options   []struct {
			Kind string `json:"kind"`
			ID   string `json:"optionId"`
		} `json:"options"`
	}
	_ = decode(event.Params, &request)
	outcome := object{"outcome": "cancelled"}
	for _, option := range request.Options {
		if option.Kind == "reject_once" {
			outcome = object{"outcome": "selected", "optionId": option.ID}
		}
	}

	tool := request.ToolCall
	operation := tool.RawInput.Command
	switch {
	case operation != "":
		operation = "the command " + quote(operation)
	case tool.RawInput.FileName != "":
		operation = "an edit of " + quote(tool.RawInput.FileName)
	case tool.Title != "":
		operation = "the tool " + quote(tool.Title)
	default:
		operation = "an operation"
	}
	t.refused = append(t.refused, operation)
	if t.req.ObserveTool != nil && tool.ToolCallID != "" {
		call := tool.RawInput.Command
		if call == "" {
			call = tool.RawInput.FileName
		}
		if call == "" {
			call = tool.Title
		}
		t.req.ObserveTool(runtime.ToolUpdate{
			TurnID: t.id, ItemID: tool.ToolCallID, Kind: toolKind(tool.Kind), Call: call, Status: "declined", Refusal: readOnlyRefusal,
		})
	}
	_ = t.session.conn.answer(event.ID, object{"outcome": outcome})
}

func quote(text string) string { return "`" + strings.ReplaceAll(text, "`", "'") + "`" }
