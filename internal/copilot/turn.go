package copilot

import (
	"encoding/json"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// readOnlyRule is added to a read-only worker's charter. Copilot tells its
// model only that a permission was denied, never why.
const readOnlyRule = "Better Orchestrator refuses every edit and command of this read-only worker that Copilot CLI asks a permission for; " +
	"Copilot CLI shows that as a permission that was denied. Do not try edits or commands that change anything; read and report instead."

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
	if d.Role == worker.Writing {
		charter += "\n\n" + gitRule
	} else {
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
	return strings.TrimLeft(strings.TrimRight(text, "\n")+"\n"+t.refusalNotes(), "\n")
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
	if t.beforeItsPrompt(event) {
		return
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

// beforeItsPrompt takes what Copilot sent before it took the request's prompt,
// which its user.message shows: the events of a turn it started by itself right
// before the prompt reached it. No drain can tell them in time, since they are
// still on their way. Such a turn ends the process. Copilot never took the
// prompt then, so it runs in the next one (converse).
func (t *turn) beforeItsPrompt(event message) bool {
	if t.taken {
		return false
	}
	switch kind := sessionEventType(event); {
	case kind == "user.message":
		t.taken = true
		return false
	case kind == "model.call_start" || t.overtaken:
		t.overtaken = true
		if t.session.handleIdle(event) {
			t.session.stopWorking()
		}
		return true
	case event.Method == "session/request_permission":
		t.session.ignore(event)
		return true
	default:
		return false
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
	RawOutput json.RawMessage `json:"rawOutput"`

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

type sessionEvent struct {
	SessionID string `json:"sessionId"`
	// AgentID names the subagent an event comes from, and ParentToolCallID
	// the call that started it. The worker's own model has neither
	// (measured).
	AgentID string `json:"agentId"`
	Type    string `json:"type"`
	Data    struct {
		creditCheckpoint
		ParentToolCallID string `json:"parentToolCallId"`

		Message   string `json:"message"`
		Model     string `json:"model"`
		ErrorType string `json:"errorType"`
		ErrorCode string `json:"errorCode"`
		// Content is the text of a user.message (assumed: the source
		// records the event, not its fields; ticket 09 checks it).
		Content string `json:"content"`
	} `json:"data"`
}

func (event sessionEvent) isCreditCapError() bool {
	return event.Data.ErrorType == "session_limits" && event.Data.ErrorCode == "ai_credit_soft_cap_exhausted"
}

func (event sessionEvent) errorText() string {
	if detail := strings.TrimSpace(event.Data.Message); detail != "" {
		return detail
	}
	return "the session reported an error without a message"
}

func (event sessionEvent) modelAgent() string {
	if event.AgentID != "" {
		return event.AgentID
	}
	return event.Data.ParentToolCallID
}

// sessionEvent reads the Copilot events the turn needs: an error fails the
// request, a model call names the model Copilot took (for auto), and a
// user.message confirms a message sent now.
func (t *turn) sessionEvent(raw json.RawMessage) {
	var event sessionEvent
	if !decode(raw, &event) || event.SessionID != t.session.sessionID {
		return
	}
	switch event.Type {
	case "session.usage_checkpoint":
		t.session.checkpoint(&t.credits, event.Data.creditCheckpoint)
	case "session.error":
		if t.creditCapExhausted {
			return
		}
		t.sessionError = event.errorText()
		if event.isCreditCapError() {
			t.markCreditsExhausted(t.sessionError)
		}
	case "session.idle":
		t.idle = true
	case "user.message":
		t.userMessage(event.Data.Content)
	case "model.call_start":
		agent := event.modelAgent()
		t.modelStartedInPrompt = true
		t.idle = false
		// Only this shows that the model went on after a refusal. Text does
		// not: Copilot's own notices and a subagent's reply look the same.
		if agent == "" {
			t.unanswered = nil
			if !t.isCanceled() {
				t.setModelCall(true)
			}
		}
		t.credits.startCall(t.session, agent)
		if model := event.Data.Model; model != "" && model != t.model {
			t.model = model
			if t.req.ObserveModel != nil {
				t.req.ObserveModel(model)
			}
		}
	case "model.call_finished":
		agent := event.modelAgent()
		t.credits.finishCall(agent)
		if agent == "" {
			t.setModelCall(false)
		}
	}
}

func (t *turn) markCreditsExhausted(detail string) {
	t.creditCapExhausted, t.sessionError = true, detail
	t.session.markCreditsExhausted(&t.credits, detail)
}

func (t *turn) setModelCall(open bool) {
	if !open && !t.modelCallOpen {
		return
	}
	t.modelCallOpen = open
	if t.req.ObserveModelCall != nil {
		t.req.ObserveModelCall(open)
	}
}
