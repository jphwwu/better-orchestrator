package opencode

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type turnUpdates struct {
	id string
	// text is the model's last message, and earlier the last message before
	// it that had text: the reply is the last message (replyText), as
	// Codex's is. messageID is the message the last chunk belongs to, and
	// messageEnded is set once a tool call or reasoning followed it, so the
	// next text chunk starts a new message.
	text strings.Builder
	// all is every text chunk of the turn, kept for a turn that ends with an
	// error: then nothing the model wrote is lost (failedReply).
	all          strings.Builder
	earlier      string
	messageID    string
	messageEnded bool
	// Every message but the reply goes to the request's history once it ends
	// (endMessage). messageItem is the history item of the message in text
	// once recorded, earlierItem that of earlier; messageCount numbers them.
	messageItem  historyItem
	earlierItem  historyItem
	messageCount int
	tool         func(runtime.ToolUpdate)
	reply        func(string)

	thinking         func(runtime.ThinkingUpdate)
	thoughtID        string
	thoughtMessageID string
	thoughtCount     int

	approvals   *runtime.ApprovalObserver
	questions   *worker.QuestionObserver
	shellCalls  map[string]approvalCall[shellInput]
	fetchCalls  map[string]approvalCall[fetchInput]
	callbackIDs map[string]bool

	// hostRuns ends the turn's host sandbox runs in progress, by permission
	// callback ID, and waits for them; hostDone delivers their outcomes to
	// the event loop (host_commands.go).
	hostRuns sandbox.HostRuns
	hostDone chan hostOutcome
	// shellToolRuns counts the runs of the shell tool (shell_tool.go), and
	// deniedRun, guarded by reportMu, is its last run Seatbelt denied
	// something in, until the next native shell request (takeDeniedRun).
	shellToolRuns int
	deniedRun     *deniedRun
	// shellToolTurn is the request's number at the shell tool; only calls
	// that arrived while it runs carry it (shellTool.beginTurn).
	shellToolTurn uint64
	// shellToolOutcomes, guarded by reportMu, wait for the tool call they
	// belong to (bindShellToolOutcome).
	shellToolOutcomes []shellToolOutcome
	// checkout is the worktree a call of the shell tool runs in when it
	// names no directory.
	checkout string
	// reportMu guards toolReports and hostResults, which approval callbacks
	// change from other goroutines. toolReports are the results of commands
	// Better Orchestrator ran instead of OpenCode, for the follow-up prompt;
	// hostResults are the host sandbox results shown for their tool calls.
	reportMu    sync.Mutex
	toolReports []string
	hostResults map[string]hostResult
	// denials are the calls of the current batch that Better Orchestrator
	// answered with a denial, in order, guarded by reportMu (interrupted.go).
	denials []batchDenial
	// lastDenial and denialCount cover the whole turn, not one batch: they
	// name the cause when OpenCode stops the turn (denialSummary).
	lastDenial  *batchDenial
	denialCount int

	// retrying is set while OpenCode retries a failed model request.
	retrying bool
	// usage collects the token usage OpenCode reports for the request.
	usage turnUsage

	// answered is set once OpenCode streams output of this prompt (model
	// text, reasoning or a tool call), which shows that the prompt is part
	// of the session even if the turn fails afterwards. Retry notices and
	// session-wide updates do not count.
	answered bool

	// canceled is set once the request was canceled while OpenCode still
	// works on the prompt: the permission requests and shell tool calls
	// that arrive until OpenCode answers the prompt run nothing
	// (cancel.go).
	canceled bool
	// openPermissions, guarded by permissionMu, are the permission requests
	// OpenCode still waits for, by callback ID, so a cancel can answer them
	// cancelled as ACP asks. observePermission learns of each one and of its
	// answer (worker.Request.ObservePermission).
	permissionMu      sync.Mutex
	openPermissions   map[string]openPermission
	observePermission func(callbackID, tool string, open bool)
}

type contentBlock struct {
	Type    string        `json:"type"`
	Text    string        `json:"text"`
	Content *contentBlock `json:"content"`
}

// replyText is the model's last message. A last message without text leaves
// the one before it, so no answer is lost.
func (turn *turnUpdates) replyText() string {
	if last := turn.text.String(); strings.TrimSpace(last) != "" {
		return last
	}
	return turn.earlier
}

// failedReply is the whole text of a turn that ends with an error, and the
// live reply follows it, so both agree with the stored one.
func (turn *turnUpdates) failedReply() string {
	all := turn.all.String()
	if all != turn.replyText() {
		turn.reply(all)
	}
	return all
}

// historyItem names an item of the request's history by the turn ID and item
// ID it was recorded with; the turn ID changes when a prompt follows.
type historyItem struct{ turnID, itemID string }

// startMessage ends the message so far; the next text is a new message.
func (turn *turnUpdates) startMessage() {
	turn.recordMessage()
	if last := turn.text.String(); strings.TrimSpace(last) != "" {
		turn.earlier, turn.earlierItem = last, turn.messageItem
	}
	turn.text.Reset()
	turn.messageItem = historyItem{}
	if turn.all.Len() != 0 {
		turn.all.WriteString("\n\n")
	}
	turn.messageEnded = false
}

// endMessage says the message in text is over: a tool call, reasoning or
// another prompt follows. A message with text goes to the request's history
// at once, before the step that follows, so it sits between the steps and
// does not grow there as the reply does.
func (turn *turnUpdates) endMessage() {
	turn.messageEnded = true
	turn.recordMessage()
}

func (turn *turnUpdates) recordMessage() {
	text := turn.text.String()
	if turn.thinking == nil || turn.messageItem != (historyItem{}) || strings.TrimSpace(text) == "" {
		return
	}
	turn.messageCount++
	turn.messageItem = historyItem{turn.id, "message-" + strconv.Itoa(turn.messageCount)}
	turn.thinking(runtime.ThinkingUpdate{TurnID: turn.messageItem.turnID, ItemID: turn.messageItem.itemID, Message: true, Text: &text, Done: true})
}

// removeReplyFromHistory drops the message that is the reply from the history,
// once the turn completed. Reasoning after the last message, or a last
// message without text that leaves the one before it as the reply, may have
// put it there.
func (turn *turnUpdates) removeReplyFromHistory() {
	if turn.thinking == nil {
		return
	}
	item := turn.earlierItem
	if strings.TrimSpace(turn.text.String()) != "" {
		item = turn.messageItem
	}
	if item != (historyItem{}) {
		turn.thinking(runtime.ThinkingUpdate{TurnID: item.turnID, ItemID: item.itemID, Message: true, Remove: true})
	}
}

func (turn *turnUpdates) usageUpdates() <-chan time.Time {
	if turn == nil || turn.usage.pending == nil {
		return nil
	}

	return turn.usage.pending.C
}

func (turn *turnUpdates) observe(sessionID string, raw json.RawMessage) {
	var event struct {
		SessionID string `json:"sessionId"`
		Update    toolCall
	}
	if err := json.Unmarshal(raw, &event); err != nil || event.SessionID != sessionID {
		return
	}

	update := event.Update
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update":
		turn.answered = true
	}
	if update.Type == "agent_message_chunk" || update.Type == "tool_call" {
		turn.finishThought()
	}
	if update.Type == "agent_thought_chunk" || update.Type == "tool_call" {
		// A message that a step or reasoning follows is not the reply.
		turn.endMessage()
	}
	if update.Type == "agent_message_chunk" || update.Type == "agent_thought_chunk" {
		// The model speaks again: the batch is over.
		turn.endBatch()
	}
	if update.Type == "session_info_update" {
		turn.observeRetry(update.Meta)
		return
	}
	if update.Type == "usage_update" {
		turn.usage.recordCost(update.Cost)
		turn.usage.recordContext(update.Used, update.Size)
		return
	}
	if turn.retrying && (update.Type == "agent_message_chunk" || update.Type == "agent_thought_chunk" || update.Type == "tool_call" || update.Type == "tool_call_update") {
		// The provider answers again; later events set their own activity.
		turn.retrying = false
		turn.tool(runtime.ToolUpdate{TurnID: turn.id, Activity: "working"})
	}

	switch update.Type {
	case "agent_thought_chunk":
		turn.observeThought(update.MessageID, update.Content)
	case "agent_message_chunk":
		var block contentBlock
		if err := json.Unmarshal(update.Content, &block); err == nil && block.Type == "text" {
			if turn.messageEnded || update.MessageID != turn.messageID {
				turn.startMessage()
			}
			turn.messageID = update.MessageID
			turn.text.WriteString(block.Text)
			turn.all.WriteString(block.Text)
			turn.reply(turn.replyText())
		}
	case "tool_call", "tool_call_update":
		if update.ID == "" {
			return
		}
		// Updates carry the tool identity only on the initial call, so both
		// observers run for every update and ignore untracked tools.
		turn.observeFetch(update)
		exitCode := turn.observeShell(update)
		var toolShell shellInput
		isShellTool := update.Title == shellToolName || update.Name == shellToolName
		if isShellTool {
			_ = json.Unmarshal(update.RawInput, &toolShell)
			if update.Status == "completed" || update.Status == "failed" {
				turn.bindShellToolOutcome(update.ID, toolShell)
			}
		}
		status, output := toolStatus(update.Status), toolContent(update.Content)
		if (status == "failed" || status == "completed") && output != nil {
			output = turn.explainInterruption(update.ID, output)
		}
		if result, ok := turn.hostResult(update.ID); ok && (update.Status == "completed" || update.Status == "failed") {
			// OpenCode shows the call as declined; the command ran in the
			// host sandbox, and this is its result.
			status, output, exitCode = "completed", &result.output, &result.exit
			if result.exit != 0 {
				status = "failed"
			}
		}
		activity := ""
		if update.Title != "" {
			activity = "Running " + update.Title
		}
		kind := update.Kind
		call := update.Title
		var shell shellInput
		if kind == "execute" || kind == "" && turn.shellCalls[update.ID].input.Command != "" {
			_, validShell := update.shellOperation()
			if validShell || update.Name == "shell" || turn.shellCalls[update.ID].input.Command != "" {
				kind = "exec"
				_ = json.Unmarshal(update.RawInput, &shell)
				call = shell.Command
			}
		}
		if isShellTool && toolShell.Command != "" {
			// A call of Better Orchestrator's shell tool shows as the
			// command it ran (shell_tool.go).
			kind, call, shell = "exec", toolShell.Command, toolShell
			if shell.Workdir == "" {
				shell.Workdir = turn.checkout
			}
			activity = "Running " + call
		}
		if update.Type == "tool_call" && kind == "" {
			kind = "tool"
		}

		turn.tool(runtime.ToolUpdate{
			TurnID: turn.id, ItemID: update.ID, Kind: kind, Call: call, Directory: shell.directory(), Background: shell.Background, Activity: activity,
			Status: status, Output: output, ExitCode: exitCode,
		})
	}
}

// refuse records on the request history why a tool call was refused without
// asking the user.
func (turn *turnUpdates) refuse(toolID, reason string) {
	if turn.tool != nil {
		turn.tool(runtime.ToolUpdate{TurnID: turn.id, ItemID: toolID, Refusal: reason})
	}
}

// The message ID distinguishes adjacent chunks, but OpenCode can reuse it
// after a tool call. Give each block its own ID for the request history.
func (turn *turnUpdates) observeThought(messageID string, content json.RawMessage) {
	if turn.thinking == nil {
		return
	}

	var block contentBlock
	if json.Unmarshal(content, &block) != nil {
		return
	}
	if block.Type != "text" {
		block.Text = ""
	}

	if messageID != "" && turn.thoughtMessageID != messageID {
		turn.finishThought()
	}
	if turn.thoughtID == "" {
		turn.thoughtCount++
		turn.thoughtID = strconv.Itoa(turn.thoughtCount)
		turn.thoughtMessageID = messageID
	}
	turn.thinking(runtime.ThinkingUpdate{TurnID: turn.id, ItemID: turn.thoughtID, Delta: block.Text})
}

func (turn *turnUpdates) finishThought() {
	if turn.thoughtID != "" {
		turn.thinking(runtime.ThinkingUpdate{TurnID: turn.id, ItemID: turn.thoughtID, Done: true})
		turn.thoughtID = ""
		turn.thoughtMessageID = ""
	}
}

// transportError is the error type OpenCode reports for a model connection
// that failed or dropped.
const transportError = "provider.transport"

// observeRetry shows OpenCode's retry of a failed model request as the
// worker's activity. OpenCode announces each attempt in the opencode/retry
// metadata of a session_info_update and clears it as the attempt starts, so
// only an announced attempt changes the activity; the next model output
// returns the worker to working.
func (turn *turnUpdates) observeRetry(meta json.RawMessage) {
	var info struct {
		Retry *struct {
			Attempt int `json:"attempt"`
			Error   struct {
				Type string `json:"type"`
			} `json:"error"`
		} `json:"opencode/retry"`
	}
	if json.Unmarshal(meta, &info) != nil || info.Retry == nil {
		return
	}

	turn.finishThought()
	activity := "Retrying the model provider"
	if info.Retry.Error.Type == transportError {
		activity = "Reconnecting to the model provider"
	}
	if info.Retry.Attempt > 0 {
		activity += fmt.Sprintf(" (attempt %d)", info.Retry.Attempt)
	}
	turn.retrying = true
	turn.tool(runtime.ToolUpdate{TurnID: turn.id, Activity: activity})
}

type toolCall struct {
	Type      string          `json:"sessionUpdate"`
	MessageID string          `json:"messageId"`
	Meta      json.RawMessage `json:"_meta"`
	ID        string          `json:"toolCallId"`
	Title     string          `json:"title"`
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"`
	Content   json.RawMessage `json:"content"`
	RawInput  json.RawMessage `json:"rawInput"`
	RawOutput json.RawMessage `json:"rawOutput"`
	// Used and Size belong to a usage_update.
	Used int64         `json:"used"`
	Size int64         `json:"size"`
	Cost *openCodeCost `json:"cost"`
}

func toolStatus(status string) string {
	switch status {
	case "pending", "in_progress":
		return "running"
	case "completed", "failed":
		return status
	default:
		return ""
	}
}

func toolContent(content json.RawMessage) *string {
	var blocks []contentBlock
	if err := json.Unmarshal(content, &blocks); err != nil {
		return nil
	}

	var text []string
	for _, block := range blocks {
		if block.Type == "content" && block.Content != nil && block.Content.Type == "text" {
			text = append(text, block.Content.Text)
		}
	}
	if len(text) == 0 {
		return nil
	}

	output := strings.Join(text, "\n")
	return &output
}

// abandon handles OpenCode's $/cancel_request for a request it sent us, such
// as an elicitation or a permission callback it gave up on mid-turn. The
// pending question or approval stops being pending; a later answer would
// reach a request OpenCode no longer waits for.
func (turn *turnUpdates) abandon(raw json.RawMessage) {
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if turn == nil || json.Unmarshal(raw, &params) != nil || len(params.RequestID) == 0 {
		return
	}

	callbackID := string(params.RequestID)
	if !turn.callbackIDs[callbackID] {
		return
	}
	// A run's outcome is dropped, so no approval opens for it.
	turn.hostRuns.Cancel(callbackID)
	if turn.questions != nil && turn.questions.Resolved != nil {
		turn.questions.Resolved(callbackID)
	}
	if turn.approvals != nil && turn.approvals.Resolved != nil {
		turn.approvals.Resolved(callbackID)
	}
}
