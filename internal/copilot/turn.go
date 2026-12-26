package copilot

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// readOnlyRule is added to a read-only worker's charter. Copilot tells its
// model only that a permission was denied, never why.
const readOnlyRule = "Better Orchestrator refuses every edit and command of this read-only worker that Copilot CLI asks a permission for; " +
	"Copilot CLI shows that as a permission that was denied. Do not try edits or commands that change anything; read and report instead."

const readOnlyFileToolsRule = "Shell commands are refused in this worker; read and search files with the file tools (view, grep, glob). " +
	"A refused command does not mean the file is unreadable."

// sessionEventMethod carries the Copilot session events initialize
// subscribed.
const sessionEventMethod = "github.com/copilot/sessionEvent"

// promptUsage is the usage of a session/prompt answer. It counts from the
// start of the Copilot process, not of the prompt. Input includes the cache
// and output the reasoning, so total is input plus output (measured with
// Copilot CLI 1.0.125).
type promptUsage struct {
	TotalTokens       int64 `json:"totalTokens"`
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	ThoughtTokens     int64 `json:"thoughtTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
}

// since returns what was used after earlier, an answer of the same process.
func (u promptUsage) since(earlier promptUsage) promptUsage {
	return promptUsage{
		TotalTokens:       max(u.TotalTokens-earlier.TotalTokens, 0),
		InputTokens:       max(u.InputTokens-earlier.InputTokens, 0),
		OutputTokens:      max(u.OutputTokens-earlier.OutputTokens, 0),
		ThoughtTokens:     max(u.ThoughtTokens-earlier.ThoughtTokens, 0),
		CachedReadTokens:  max(u.CachedReadTokens-earlier.CachedReadTokens, 0),
		CachedWriteTokens: max(u.CachedWriteTokens-earlier.CachedWriteTokens, 0),
	}
}

func (u promptUsage) counts() worker.TokenCounts {
	return worker.TokenCounts{
		TotalTokens:           u.TotalTokens,
		InputTokens:           u.InputTokens,
		CachedInputTokens:     u.CachedReadTokens,
		CacheWriteInputTokens: u.CachedWriteTokens,
		OutputTokens:          u.OutputTokens,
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
		charter += "\n\n" + readOnlyRule + "\n\n" + readOnlyFileToolsRule
	}
	if strings.TrimSpace(history) == "" {
		return charter
	}
	return charter + "\n\n" + strings.TrimRight(history, "\n")
}

// lastMessage is the text of the model's last message of the request, as
// Codex's reply is. The messages before it, such as "I'll now check ...",
// are not part of the reply. A last message without text leaves the one
// before it, so no answer is lost.
func (t *turn) lastMessage() string {
	if last := t.text.String()[t.messageStart:]; strings.TrimSpace(last) != "" {
		return last
	}
	return t.earlier
}

// startMessage ends the message so far and starts the next one in text.
func (t *turn) startMessage() {
	t.recordMessage()
	if last := t.text.String()[t.messageStart:]; strings.TrimSpace(last) != "" {
		t.earlier, t.earlierItem = last, t.messageItem
	}
	t.messageItem = ""
	if t.text.Len() != 0 {
		t.text.WriteString("\n\n")
	}
	t.messageStart = t.text.Len()
}

// endMessage says the last message is over: a tool call, or the end of a
// prompt with another one to follow, comes next. A message with text goes to
// the request's history at once, before the step that follows, so it sits
// between the steps and does not grow there as the reply does. The text that
// follows is a message of its own.
func (t *turn) endMessage() {
	t.separate = true
	t.recordMessage()
}

func (t *turn) recordMessage() {
	text := t.text.String()[t.messageStart:]
	if t.req.ObserveThinking == nil || t.messageItem != "" || strings.TrimSpace(text) == "" {
		return
	}
	t.messageCount++
	t.messageItem = "message-" + strconv.Itoa(t.messageCount)
	t.req.ObserveThinking(runtime.ThinkingUpdate{TurnID: t.id, ItemID: t.messageItem, Message: true, Text: &text, Done: true})
}

// removeReplyFromHistory drops the message that is the reply from the
// history, once the turn completed: a last message without text leaves the
// one before it as the reply, and that one is in the history already.
func (t *turn) removeReplyFromHistory() {
	if t.req.ObserveThinking == nil {
		return
	}
	item := t.earlierItem
	if strings.TrimSpace(t.text.String()[t.messageStart:]) != "" {
		item = t.messageItem
	}
	if item != "" {
		t.req.ObserveThinking(runtime.ThinkingUpdate{TurnID: t.id, ItemID: item, Message: true, Remove: true})
	}
}

// observeReply passes the reply to ObserveReply once it changed, so the live
// reply and the stored one agree.
func (t *turn) observeReply(reply string) {
	if t.req.ObserveReply != nil && reply != t.observedReply {
		t.observedReply = reply
		t.req.ObserveReply(reply)
	}
}

// failedReply is the whole text of a turn that ends with an error, with the
// refusal notes: nothing the worker wrote before the failure is lost, and a
// last message that is only a runtime status line does not hide it.
func (t *turn) failedReply() string {
	return t.withRefusalNotes(t.text.String())
}

func (t *turn) withRefusalNotes(text string) string {
	if len(t.refused) == 0 {
		return text
	}
	return strings.TrimLeft(strings.TrimRight(text, "\n")+"\n"+t.refusalNotes(), "\n")
}

// reply is the last message, followed by the operations the service
// refused, so the coordinating agent learns what was not done and why.
func (t *turn) reply() string {
	return t.withRefusalNotes(t.lastMessage())
}

// reportUsage hands the tokens since the process's last answer to the
// request's cost record. final says the request completed with them; otherwise
// they are partial. What fills the context comes from usage_update, so the
// report repeats its last one.
func (t *turn) reportUsage(usage *promptUsage, final bool) {
	if usage == nil {
		return
	}
	counts := usage.since(t.session.reportedUsage).counts()
	t.session.reportedUsage = *usage
	if t.req.ObserveRequestUsage != nil {
		t.req.ObserveRequestUsage(worker.RequestUsage{Tokens: counts, HasTokens: true, Final: final})
	}
	if t.req.ObserveUsage != nil {
		latest := counts
		if t.contextWindow > 0 {
			latest.TotalTokens = t.contextUsed
		}
		t.req.ObserveUsage(worker.UsageUpdate{Latest: &latest, Increase: counts, ContextWindow: t.contextWindow})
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
	t.session.captureMCPStatus(event)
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
		t.handleElicitation(event)
	default:
		if len(event.ID) != 0 && event.Method != "" {
			_ = t.session.conn.refuse(event.ID, -32601, "unsupported client operation")
		}
	}
}

type toolUpdate struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content"`
	MessageID     string          `json:"messageId"`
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
			// Copilot sends the notice whole. It is no text of the model: as
			// the last message it would replace the reply.
			if t.session.maxCredits > 0 && isSpendingNotice(block.Text) {
				return
			}
			// The model's messages between its steps, and Copilot's notices,
			// each have an ID; the chunks of one message share it.
			if t.separate || update.MessageID != t.messageID {
				t.startMessage()
			}
			t.separate, t.messageID = false, update.MessageID
			t.text.WriteString(block.Text)
			t.observeReply(t.reply())
		}
	case "tool_call", "tool_call_update":
		if update.SessionUpdate == "tool_call" {
			// The text after a tool call is a message of its own, also when
			// Copilot reuses the message ID.
			t.endMessage()
		}
		t.tool(update)
	case "usage_update":
		if update.Used <= 0 || update.Size <= 0 {
			return
		}
		t.contextUsed, t.contextWindow = update.Used, update.Size
		if t.req.ObserveUsage != nil {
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
		t.sessionError = t.session.imported.diagnostic(event.errorText())
		if event.isCreditCapError() {
			t.markCreditsExhausted(t.sessionError)
		}
	case "user.message":
		// Copilot has the charter and the excerpts now.
		t.session.prefix = ""
		t.userMessage(event.Data.Content)
	case "model.call_start":
		agent := event.modelAgent()
		t.modelStartedInPrompt = true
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

// markLimitNotice records the credit limit from Copilot's notice, which
// carries no session.error. The request's error says the limit ended it.
func (t *turn) markLimitNotice(notice string) {
	t.markCreditsExhausted(notice)
	t.sessionError = "the Copilot CLI credit limit ended the request: " + t.session.imported.diagnostic(notice)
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
