package claudecode

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type streamEvent struct {
	Type           string
	Subtype        string
	SessionID      string `json:"session_id"`
	ParentToolID   string `json:"parent_tool_use_id"`
	Model          string
	PermissionMode string
	Tools          []string
	MCPServers     []json.RawMessage `json:"mcp_servers"`

	Message       json.RawMessage
	Event         json.RawMessage
	RateLimitInfo json.RawMessage `json:"rate_limit_info"`

	ResultText     string `json:"result"`
	IsError        bool   `json:"is_error"`
	APIErrorStatus int    `json:"api_error_status"`

	// APIKeySource is set on system/init: where the session's API key came
	// from, or "none". Usage and TotalCostUSD belong to a result event: the
	// turn's tokens and Claude Code's running total at API list prices.
	APIKeySource string       `json:"apiKeySource"`
	Usage        *claudeUsage `json:"usage"`
	TotalCostUSD *float64     `json:"total_cost_usd"`

	// api_retry events announce Claude Code's own retry of a model request.
	Attempt     int  `json:"attempt"`
	MaxRetries  int  `json:"max_retries"`
	ErrorStatus *int `json:"error_status"`

	// Error is Claude Code's category of a failed model request, on api_retry
	// events and on the assistant message it gives up with. It is kept raw so
	// that another shape cannot make the whole event unreadable.
	Error json.RawMessage
}

// authenticationFailedError is the category Claude Code gives a model request
// whose login the provider rejected.
const authenticationFailedError = "authentication_failed"

func (e streamEvent) errorCategory() string {
	var category string
	_ = json.Unmarshal(e.Error, &category)
	return category
}

// loginEvidence is what Claude Code's structured fields said about the login
// in the current turn. Text alone never sets it, so a task, a tool's output or
// the model cannot.
type loginEvidence struct {
	// retried401 is set when Claude Code announced that it retries a request
	// the provider rejected with API status 401.
	retried401 bool
	// gaveUp is set when Claude Code ended a request with an authentication
	// error.
	gaveUp bool
	// expired is set when the text of that error says the login expired.
	expired bool
}

func (l loginEvidence) found() bool {
	return l.retried401 || l.gaveUp
}

type contentBlock struct {
	Type     string
	ID       string
	Name     string
	Thinking string
	Input    struct {
		Path       string
		FilePath   string `json:"file_path"`
		Pattern    string
		Command    string
		Background bool `json:"run_in_background"`
	}
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
	Content   json.RawMessage
}

type turnUpdates struct {
	id    string
	tool  func(runtime.ToolUpdate)
	reply func(string)

	thinking thinkingStream
	// usage collects the request's token counts and cost figure.
	usage requestUsage
	// observeEvent is worker.Request.ObserveEvent, called for every stream event.
	observeEvent      func()
	observePlanLimits func(PlanLimits)
	text              strings.Builder
	approvals         *runtime.ApprovalObserver
	hostExit          func(itemID string) *int
	refusal           func(itemID string) string
	// steering takes messages into the running turn of a session with the
	// control stream (send_now.go).
	steering     *worker.Steering
	startedModel bool
	// writerPrompted excludes the empty policy check and read-only turns.
	writerPrompted bool
	// startedTool covers tool_use events and permission callbacks that can
	// run a tool before its tool_use event arrives.
	startedTool bool
	result      struct {
		Text                 string
		Seen                 bool
		Failed               bool
		AuthenticationFailed bool
		// LoginExpired is set when the provider's text says the login expired.
		LoginExpired bool
		// MaxTurns is set when Claude Code stopped at its turn limit.
		MaxTurns  bool
		APIStatus int
	}
	login loginEvidence

	// retrying is set while Claude Code retries a failed model request;
	// connectionRetried records that its latest retry followed a lost model
	// connection rather than a provider error with an HTTP status. The
	// stream resuming clears it, so it only describes a retry that never
	// recovered.
	retrying          bool
	connectionRetried bool
}

func (t *turnUpdates) observe(event streamEvent) {
	if t.observeEvent != nil {
		t.observeEvent()
	}
	if event.ParentToolID != "" {
		return
	}
	if event.Type == "system" && event.Subtype == "api_retry" {
		t.observeRetry(event)
		return
	}
	if t.retrying && event.Type == "stream_event" {
		// The provider streams again; later events set their own activity.
		// A failed request ends with a synthetic assistant message, not a stream.
		t.retrying = false
		t.connectionRetried = false
		// The retry recovered. An error Claude Code gave up with stays, since
		// this stream may answer another request of the turn.
		if !t.login.gaveUp {
			t.login = loginEvidence{}
		}
		t.tool(runtime.ToolUpdate{TurnID: t.id, Activity: "working"})
	}

	switch event.Type {
	case "system":
		if event.Subtype == "init" {
			t.usage.apiKeySource = event.APIKeySource
		}
	case "rate_limit_event":
		if t.observePlanLimits != nil {
			if limits := readPlanLimits(event.RateLimitInfo); len(limits) > 0 {
				t.observePlanLimits(limits)
			}
		}
	case "stream_event":
		t.observePartial(event.Event)
	case "assistant":
		t.startedModel = true
		t.observeError(event)
		t.observeMessage(event.Message)
	case "user":
		t.observeMessage(event.Message)
	case "result":
		t.usage.observeResult(event)
		t.result.Seen = true
		t.result.Text = event.ResultText
		t.result.Failed = event.IsError || event.Subtype != "success"
		t.result.APIStatus = event.APIErrorStatus
		t.result.MaxTurns = event.Subtype == "error_max_turns"
		t.observeResultLogin(event)
	}
}

// observeResultLogin decides whether the turn's result is a failed login. A
// result that names another cause, an HTTP status or a limit, overrides what
// the turn showed before; a result without one does not.
func (t *turnUpdates) observeResultLogin(event streamEvent) {
	t.result.AuthenticationFailed = false
	t.result.LoginExpired = false
	if !t.result.Failed || (event.Subtype != "success" && event.Subtype != "error_during_execution") {
		return
	}

	status := event.APIErrorStatus
	text := strings.ToLower(strings.TrimSpace(event.ResultText))
	// Older CLI versions also emit standalone login messages without a
	// status. Match those messages in full: result text can quote the task
	// or a tool's output.
	named := status == http.StatusUnauthorized || status == http.StatusForbidden ||
		status == 0 && (text == "not logged in" || text == "not logged in · please run /login" ||
			text == "invalid api key · please run /login")
	// A connection lost after the authentication error is the later cause.
	earlier := status == 0 && t.login.found() && !t.connectionRetried

	t.result.AuthenticationFailed = named || earlier
	t.result.LoginExpired = named && strings.Contains(text, "expired") ||
		(earlier || status == http.StatusUnauthorized) && t.login.expired
	if earlier && t.login.retried401 {
		t.result.APIStatus = http.StatusUnauthorized
	}
}

// observeError keeps the category of the error Claude Code ended a model
// request with, which it sends as a message of its own.
func (t *turnUpdates) observeError(event streamEvent) {
	switch event.errorCategory() {
	case "", "unknown":
	case authenticationFailedError:
		var message struct{ Content []struct{ Text string } }
		_ = json.Unmarshal(event.Message, &message)
		for _, block := range message.Content {
			t.login.expired = t.login.expired || strings.Contains(strings.ToLower(block.Text), "expired")
		}
		t.login.gaveUp = true
		t.retrying, t.connectionRetried = false, false
	default:
		t.login = loginEvidence{}
	}
}

// nextTurn forgets the result of a turn after which the same process runs
// another one, and what that turn showed about the login.
func (t *turnUpdates) nextTurn() {
	var none turnUpdates
	t.result, t.login = none.result, none.login
}

// observeRetry shows Claude Code's retry of a failed model request as the
// worker's activity. A retry without an HTTP status follows a lost
// connection; one with a status follows a provider error such as a rate limit.
func (t *turnUpdates) observeRetry(event streamEvent) {
	t.connectionRetried = event.ErrorStatus == nil
	activity := "Retrying the model provider"
	if t.connectionRetried {
		activity = "Reconnecting to the model provider"
	}
	if event.Attempt > 0 && event.MaxRetries > 0 {
		activity += fmt.Sprintf(" (%d/%d)", event.Attempt, event.MaxRetries)
	}

	switch status := event.ErrorStatus; {
	case status == nil:
		// A lost connection says nothing about the login.
	case *status == http.StatusUnauthorized && event.errorCategory() == authenticationFailedError:
		t.login.retried401 = true
	case *status != http.StatusUnauthorized && !t.login.gaveUp:
		t.login = loginEvidence{}
	}

	t.retrying = true
	t.tool(runtime.ToolUpdate{TurnID: t.id, Activity: activity})
}

func (t *turnUpdates) observePartial(data json.RawMessage) {
	var event struct {
		Type    string
		Index   int
		Message struct{ ID string }
		Block   contentBlock `json:"content_block"`
		Delta   struct {
			Type     string
			Text     string
			Thinking string
		}
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return
	}

	switch {
	case event.Type == "message_start":
		t.thinking.startMessage(event.Message.ID)
	case event.Type == "message_stop":
		t.thinking.finishMessage()
	case event.Type == "content_block_delta" && event.Delta.Type == "text_delta":
		t.text.WriteString(event.Delta.Text)
		t.reply(t.text.String())
	case event.Type == "content_block_start" && event.Block.Type == "tool_use":
		t.thinking.recordPosition(event.Index, runtime.ThinkingAnchor{TurnID: t.id, ItemID: event.Block.ID, Tool: true})
		t.startTool(event.Block)
	case event.Type == "content_block_start" && event.Block.isThinking():
		t.thinking.startBlock(event.Index, event.Block)
	case event.Type == "content_block_delta" && event.Delta.Type == "thinking_delta":
		t.thinking.appendBlock(event.Index, event.Delta.Thinking)
	case event.Type == "content_block_stop":
		t.thinking.finishBlock(event.Index)
	}
}

func (t *turnUpdates) observeMessage(data json.RawMessage) {
	var message struct {
		ID      string
		Content []contentBlock
		Usage   *claudeUsage
	}
	if err := json.Unmarshal(data, &message); err != nil {
		return
	}
	t.usage.observeMessage(message.ID, message.Usage)

	// A completed message can reveal a thinking block whose later blocks
	// already streamed. Place it before the next recorded item in the message.
	var pending []runtime.ThinkingUpdate
	emitThinking := func(before *runtime.ThinkingAnchor) {
		for _, update := range pending {
			update.Before = before
			t.thinking.observe(update)
		}
		pending = nil
	}

	positions := t.thinking.positions[message.ID]
	split := len(message.Content) == 1
	for index, block := range message.Content {
		contentIndex := index
		if split {
			contentIndex = -1
		}
		if positions != nil {
			contentIndex = positions.completeBlock(contentIndex, block)
		}

		switch block.Type {
		case "thinking", "redacted_thinking":
			if t.thinking.observe == nil {
				continue
			}

			update, streamed := t.thinking.completeBlock(message.ID, block, contentIndex)
			if !streamed {
				pending = append(pending, update)
				if split && positions != nil {
					emitThinking(positions.anchorAfter(contentIndex))
				}
				continue
			}

			emitThinking(&runtime.ThinkingAnchor{TurnID: update.TurnID, ItemID: update.ItemID})
			if update.Text != nil {
				t.thinking.observe(update)
			}
		case "tool_use":
			emitThinking(&runtime.ThinkingAnchor{TurnID: t.id, ItemID: block.ID, Tool: true})
			t.startTool(block)
		case "tool_result":
			t.finishTool(block)
		}
	}
	emitThinking(nil)
}

func (t *turnUpdates) startTool(block contentBlock) {
	t.startedTool = true
	details := []string{block.Name}
	for _, part := range []string{block.Input.FilePath, block.Input.Pattern, block.Input.Path, block.Input.Command} {
		if part != "" {
			details = append(details, part)
		}
	}

	call := strings.Join(details, " ")
	t.tool(runtime.ToolUpdate{
		TurnID: t.id, ItemID: block.ID, Kind: strings.ToLower(block.Name), Call: call, Background: block.Input.Background,
		Activity: "Running " + call, Status: "running", MCPServer: mcpServerOf(block.Name),
	})
}

// mcpServerOf is the MCP server in a tool name of the form
// mcp__SERVER__TOOL, which Claude Code gives the tools of an MCP server; it
// is empty for any other tool.
func mcpServerOf(tool string) string {
	rest, found := strings.CutPrefix(tool, "mcp__")
	if !found {
		return ""
	}
	server, _, found := strings.Cut(rest, "__")
	if !found {
		return ""
	}
	return server
}

func (t *turnUpdates) finishTool(block contentBlock) {
	var exitCode *int
	if t.hostExit != nil {
		exitCode = t.hostExit(block.ToolUseID)
	}

	failed := block.IsError
	if exitCode != nil {
		failed = *exitCode != 0
	}

	status := "completed"
	if failed {
		status = "failed"
	}

	refusal := ""
	if t.refusal != nil {
		refusal = t.refusal(block.ToolUseID)
	}

	output := toolContent(block.Content)
	t.tool(runtime.ToolUpdate{
		TurnID: t.id, ItemID: block.ToolUseID, Status: status, ExitCode: exitCode, Output: &output, Refusal: refusal,
	})
	if t.approvals != nil && t.approvals.Completed != nil {
		t.approvals.Completed(block.ToolUseID, status, exitCode)
	}
}

var errMissingResult = errors.New("Claude Code exited without a request result; check the installation and configured access with claude auth status")

// missingResult is the error of a stream that ended without a result. A
// login rejected before that stays named.
func (t *turnUpdates) missingResult() error {
	if !t.login.found() || t.connectionRetried {
		return errMissingResult
	}
	status := 0
	if t.login.retried401 {
		status = http.StatusUnauthorized
	}
	return fmt.Errorf("Claude Code authentication failed%s; %s. %w",
		loginDetail(status, t.login.expired), loginRemedy, errMissingResult)
}

// loginDetail is what is known about a rejected login, in parentheses, or "".
func loginDetail(status int, expired bool) string {
	var known []string
	if status != 0 {
		known = append(known, fmt.Sprintf("API status %d", status))
	}
	if expired {
		known = append(known, "login expired")
	}
	if len(known) == 0 {
		return ""
	}
	return " (" + strings.Join(known, ", ") + ")"
}

// A writer can lose the stream before the second init, during a tool call,
// or at EOF without a result. None of these proves the task did no work.
func (t *turnUpdates) writerStreamError(readError error) error {
	if !t.writerPrompted || t.result.Seen {
		return readError
	}
	if readError == nil {
		readError = t.missingResult()
	}
	return fmt.Errorf("%w. %w", readError, worker.ErrUncertainWrite)
}

func (t *turnUpdates) outcome(processError error) error {
	switch {
	case t.result.AuthenticationFailed:
		return t.authenticationError()
	case !t.result.Seen:
		return t.missingResult()
	case t.result.Failed && t.result.MaxTurns:
		// The result names the cause; an earlier retry does not change it.
		return errors.New("Claude Code stopped at its maximum number of turns; check max turns in the Claude Code settings or split the task")
	case t.result.Failed && t.connectionRetried && t.result.APIStatus == 0:
		// A failure with an HTTP status has a provider cause, not a lost connection.
		return errors.New("Claude Code lost the connection to the model provider after its retries; check the network and retry the request")
	case t.result.Failed || processError != nil:
		return errors.New("Claude Code could not complete the request; check the configured provider and try again")
	default:
		return nil
	}
}

// loginRejected reports that the turn failed because the provider answered
// with API status 401, as it does for an expired login.
func (t *turnUpdates) loginRejected() bool {
	return t.result.AuthenticationFailed && t.result.APIStatus == http.StatusUnauthorized
}

// retrySafe reports that the turn neither called a tool nor streamed text,
// so running its task again repeats no work.
func (t *turnUpdates) retrySafe() bool {
	return !t.startedTool && t.text.Len() == 0
}

// authenticationError names the provider's answer, so that an expired login
// can be told apart from a missing one or a wrong key. Claude Code refreshes
// an expired access token by saving a new one, which the worker sandbox does
// not allow (ticket 17 of the OpenCode integration); Session.Run renews the
// login outside the sandbox for the first-party provider. Provider
// texts can echo credentials, so only the status and whether the text says
// the login expired are passed on.
func (t *turnUpdates) authenticationError() error {
	switch {
	case t.result.LoginExpired && (t.result.APIStatus == http.StatusUnauthorized || t.result.APIStatus == 0):
		return errors.New("Claude Code authentication failed" + loginDetail(t.result.APIStatus, true) + "; Claude Code may not be " +
			"able to save a refreshed login in the worker sandbox, so run it once outside the sandbox, for example " +
			"claude -p hi, and retry the request, or " + loginRemedy)
	case t.result.APIStatus == http.StatusUnauthorized:
		return errors.New("Claude Code authentication failed (API status 401); if the login expired, run Claude Code " +
			"once outside the worker sandbox, for example claude -p hi, and retry the request; otherwise check the " +
			"configured credentials or " + loginRemedy)
	case t.result.APIStatus == http.StatusForbidden:
		return errors.New("Claude Code authentication failed (API status 403): the provider refused access; " +
			"check the account's access to the configured provider or " + loginRemedy)
	default:
		return errors.New(loginError)
	}
}

func toolContent(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}

	var blocks []struct {
		Type string
		Text string
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}

	var lines []string
	for _, block := range blocks {
		if block.Type == "text" {
			lines = append(lines, block.Text)
		}
	}

	return strings.Join(lines, "\n")
}
