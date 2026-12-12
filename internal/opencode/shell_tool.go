package opencode

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/githubread"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// The shell tool is how a command Better Orchestrator runs instead of
// OpenCode (host sandbox, Git broker, a read-only worker's dependency
// caches) comes back as the tool call's own result. OpenCode 2.5 calls the
// MCP servers an ACP client names in session/new; an MCP tool's result is
// an ordinary tool result, so the other calls of the batch keep running
// and the turn goes on. A declined permission request, the only other
// answer ACP offers, interrupts every sibling call and ends the turn
// (ADR 0012).
const (
	// shellToolServer is the MCP server's name; OpenCode prefixes it to
	// the tool name the model sees (shellToolName).
	shellToolServer = "better_orchestrator"
	shellToolName   = shellToolServer + "_shell"
)

// shellToolInstructions reach the model as the MCP server's instructions,
// so only a worker that has the tool reads them.
const shellToolInstructions = "Run shell commands with " + shellToolName + ". Its result is the command's output and real exit code. " +
	"Use OpenCode's own shell tool only for a command " + shellToolName + " says needs the user's approval, and for background commands."

const shellToolDescription = "Run a shell command in the worktree, in the foreground, and return its output and exit code. " +
	"Better Orchestrator runs it in its host sandbox (no network, no iOS Simulator), stages and commits through its Git broker, " +
	"or says that the command needs the user's approval; then run it with OpenCode's own shell tool, which asks."

// shellToolRequestLimit bounds one JSON-RPC message from OpenCode.
const shellToolRequestLimit = 1 << 20

// shellTool is the MCP server of one worker session. It listens on a
// loopback port of its own and accepts only requests that carry its random
// token, which reaches OpenCode in session/new over the ACP pipe and is
// written nowhere else. It runs nothing itself: every call goes to the
// session's event loop (Session.runShellTool), which applies the same
// routing as OpenCode's own shell permission requests.
type shellTool struct {
	githubRead []string
	noShell    bool
	url, token string
	calls      chan shellToolCall
	server     *http.Server
	closed     chan struct{}
	closeOnce  sync.Once

	mu        sync.Mutex
	sessionID string
	// turn counts the requests the session ran; a call carries the count
	// at its arrival, so a call that arrived before a request started
	// never runs in it (beginTurn).
	turn uint64
}

// shellToolCall is one call of the tool on its way to the event loop. ctx
// ends when OpenCode stops waiting for it: the call was interrupted, or
// OpenCode exited. turn is the request it arrived in (shellTool.turn).
// answer delivers the result exactly once.
type shellToolCall struct {
	ctx        context.Context
	githubArgs json.RawMessage
	input      shellInput
	turn       uint64
	answer     func(shellToolResult)
}

// shellToolResult is the tool's result. isError marks a call that did not
// run the command; a command that ran and failed is a result like any
// other, with its exit code in the text.
type shellToolResult struct {
	text    string
	isError bool
}

func startWorkerTool(shell bool, repositories []string) (*shellTool, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		_ = listener.Close()
		return nil, err
	}

	tool := &shellTool{githubRead: repositories, noShell: !shell,
		url:    "http://" + listener.Addr().String() + "/mcp",
		token:  base64.RawURLEncoding.EncodeToString(secret),
		calls:  make(chan shellToolCall),
		closed: make(chan struct{}),
	}
	tool.server = &http.Server{Handler: tool, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = tool.server.Serve(listener) }()
	return tool, nil
}

// Close stops the server. Calls in progress see their context end.
func (t *shellTool) Close() {
	if t == nil {
		return
	}
	t.closeOnce.Do(func() {
		close(t.closed)
		_ = t.server.Close()
	})
}

// setSession names the one OpenCode session whose calls the tool accepts.
func (t *shellTool) setSession(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessionID = id
}

func (t *shellTool) session() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

// beginTurn starts a request of the session and returns its number. Calls
// that arrived earlier, also a call of a canceled request that still
// waits for the event loop, carry a smaller one and are refused
// (Session.runShellTool). A session without the tool returns 0.
func (t *shellTool) beginTurn() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turn++
	return t.turn
}

func (t *shellTool) currentTurn() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.turn
}

// mcpServer is the tool's entry in ACP's mcpServers.
func (t *shellTool) mcpServer() object {
	return object{
		"type": "http", "name": shellToolServer, "url": t.url,
		"headers": []object{{"name": "Authorization", "value": "Bearer " + t.token}},
	}
}

func (t *shellTool) instructions() string {
	if t.noShell {
		return "Read the named GitHub repositories with github_read."
	}
	return shellToolInstructions
}

func (t *shellTool) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A browser page could reach a loopback port; it cannot set the token,
	// and a request that names an origin is refused before the token is
	// even looked at.
	if r.Header.Get("Origin") != "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+t.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		// No server-initiated stream: every answer goes with its request.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, shellToolRequestLimit)).Decode(&request); err != nil {
		writeShellToolMessage(w, message{Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if len(request.ID) == 0 {
		// A notification: nothing to answer.
		w.WriteHeader(http.StatusAccepted)
		return
	}

	response := message{ID: request.ID}
	switch request.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(request.Params, &params)
		version := params.ProtocolVersion
		if version == "" {
			version = "2025-06-18"
		}
		response.Result = marshal(object{
			"protocolVersion": version, "capabilities": object{"tools": object{}},
			"serverInfo":   object{"name": "better-orchestrator", "version": "1"},
			"instructions": t.instructions(),
		})
	case "ping":
		response.Result = marshal(object{})
	case "tools/list":
		tools := []any{}
		if !t.noShell {
			tools = append(tools, object{
				"name": "shell", "description": shellToolDescription,
				"inputSchema": object{
					"type": "object", "required": []string{"command"}, "additionalProperties": false,
					"properties": object{
						"command":     object{"type": "string", "description": "The command, run by /bin/sh"},
						"workdir":     object{"type": "string", "description": "Absolute directory inside the worktree; the worktree by default"},
						"description": object{"type": "string", "description": "What the command is for, in a few words"},
					},
				},
			})
		}
		if len(t.githubRead) > 0 {
			tools = append(tools, githubread.Tool(t.githubRead))
		}
		response.Result = marshal(object{"tools": tools})
	case "tools/call":
		result, failure := t.call(r.Context(), request.Params)
		if failure != nil {
			response.Error = failure
			break
		}
		response.Result = marshal(object{
			"content": []object{{"type": "text", "text": result.text}}, "isError": result.isError,
		})
	default:
		response.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	writeShellToolMessage(w, response)
}

// call hands one tools/call to the session and waits for its result.
func (t *shellTool) call(ctx context.Context, raw json.RawMessage) (shellToolResult, *rpcError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      struct {
			SessionID string `json:"ai.opencode/sessionID"`
		} `json:"_meta"`
	}
	if json.Unmarshal(raw, &params) != nil || !(params.Name == "shell" && !t.noShell || params.Name == githubread.ToolName && len(t.githubRead) > 0) {
		return shellToolResult{}, &rpcError{Code: -32602, Message: "unknown tool"}
	}
	if session := t.session(); session == "" || params.Meta.SessionID != session {
		return shellToolResult{}, &rpcError{Code: -32602, Message: "the call does not belong to this worker's session"}
	}
	var arguments struct {
		Command     string `json:"command"`
		Workdir     string `json:"workdir"`
		Description string `json:"description"`
	}
	if params.Name == "shell" && (json.Unmarshal(params.Arguments, &arguments) != nil || arguments.Command == "") {
		return shellToolResult{text: "Better Orchestrator needs a command.", isError: true}, nil
	}

	answers := make(chan shellToolResult, 1)
	var once sync.Once
	call := shellToolCall{
		ctx:   ctx,
		input: shellInput{Command: arguments.Command, Workdir: arguments.Workdir, Description: arguments.Description},
		turn:  t.currentTurn(),
		answer: func(result shellToolResult) {
			once.Do(func() { answers <- result })
		},
	}
	if params.Name == githubread.ToolName {
		call.githubArgs = params.Arguments
		if call.githubArgs == nil {
			call.githubArgs = json.RawMessage("null")
		}
	}
	select {
	case t.calls <- call:
	case <-ctx.Done():
		return shellToolResult{}, &rpcError{Code: -32603, Message: "the call ended before it ran"}
	case <-t.closed:
		return shellToolResult{}, &rpcError{Code: -32603, Message: "the worker session ended"}
	}
	select {
	case result := <-answers:
		return result, nil
	case <-ctx.Done():
		return shellToolResult{}, &rpcError{Code: -32603, Message: "the call ended before its command finished"}
	case <-t.closed:
		return shellToolResult{}, &rpcError{Code: -32603, Message: "the worker session ended"}
	}
}

func writeShellToolMessage(w http.ResponseWriter, response message) {
	response.JSONRPC = "2.0"
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

// shellToolCalls delivers the tool's calls to the event loop; nil, which
// never delivers, for a session without the tool.
func (s *Session) shellToolCalls() chan shellToolCall {
	if s.shellTool == nil {
		return nil
	}
	return s.shellTool.calls
}

// shellToolMissingNote is the worker status note of an OpenCode that cannot
// call the shell tool (ADR 0012).
const shellToolMissingNote = "This OpenCode gets the results of commands Better Orchestrator runs for it in a follow-up message, " +
	"so other calls of the same step may be interrupted; OpenCode 2.5 receives them as the calls' own results."

// offerShellTool adds the shell tool to the parameters of session/new or
// session/resume, when this OpenCode calls it.
func (s *Session) offerShellTool(params object) object {
	if s.shellTool != nil {
		params["mcpServers"] = []any{s.shellTool.mcpServer()}
	}
	return params
}

// runShellTool answers one call of the shell tool. It runs in the event
// loop, routes the command like OpenCode's own shell permission requests,
// and delivers the result to the call instead of a follow-up prompt.
func (s *Session) runShellTool(ctx context.Context, turn *turnUpdates, call shellToolCall) {
	if turn == nil {
		call.answer(shellToolResult{text: "Better Orchestrator runs commands only while a request of this worker runs.", isError: true})
		return
	}
	if turn.canceled {
		call.answer(shellToolResult{text: "Better Orchestrator did not run the command: the request was canceled.", isError: true})
		return
	}
	if call.turn != turn.shellToolTurn {
		// The call arrived before this request started: it belongs to an
		// earlier one, a canceled one among them, and nothing of it runs.
		call.answer(shellToolResult{text: "Better Orchestrator did not run the command: it belongs to an earlier request of this worker, which has ended.", isError: true})
		return
	}
	if call.githubArgs != nil {
		turn.hostRuns.Go(ctx, turn.nextShellToolRun(), func(ctx context.Context, finish func() bool) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(call.ctx, cancel)()
			text, err := githubread.Read(ctx, s.shellTool.githubRead, call.githubArgs, s.checkout, s.temporaryDirectory, s.hostDirs.Root)
			if err != nil {
				text = err.Error()
			}
			stopped := ctx.Err() != nil
			if !finish() || stopped {
				call.answer(shellToolResult{text: "GitHub read canceled.", isError: true})
				return
			}
			call.answer(shellToolResult{text: text, isError: err != nil})
		})
		return
	}
	// refuse answers a call whose command did not run; reason, if any, is
	// what the request history shows for it.
	refuse := func(text, reason string) {
		turn.recordShellToolOutcome(call.input, shellToolOutcome{refusal: reason})
		call.answer(shellToolResult{text: text, isError: true})
	}
	// Only the next native request may take a stored denial, and only
	// if no other call of the tool came between (takeDeniedRun).
	turn.forgetDeniedRun()
	input := call.input
	if input.Workdir == "" {
		input.Workdir = s.checkout
	}
	if !filepath.IsAbs(input.Workdir) || !s.validShellDirectory(input.Workdir) {
		refuse(fmt.Sprintf("Better Orchestrator refused the command without running it: its directory %q is not inside the worktree.", input.Workdir), "")
		return
	}

	switch {
	case s.readOnlyScope != nil:
		if _, _, err := sandbox.DependencyCacheCommand(input.Command, input.directory(), *s.readOnlyScope); err != nil {
			refuse(fmt.Sprintf("Better Orchestrator refused the command without asking: %v\nCommand: %q", err, input.Command), err.Error())
			return
		}
		s.runShellToolInHostSandbox(ctx, turn, call, input, true)
		return
	case s.shellScope == nil:
		refuse("Better Orchestrator refused the command: this worker has no shell.", "")
		return
	}

	verdict, _ := s.shellVerdict(input)
	if (verdict == sandbox.HostSandbox || verdict == sandbox.Read) && s.hostDirs.Root == "" {
		// Nothing runs through the tool without the host sandbox.
		verdict = sandbox.Ask
	}
	switch verdict {
	case sandbox.Read, sandbox.HostSandbox:
		s.runShellToolInHostSandbox(ctx, turn, call, input, false)
	case sandbox.Commit:
		// The broker stops when OpenCode stops waiting for the call too.
		brokerCtx, stop := context.WithCancel(ctx)
		defer stop()
		defer context.AfterFunc(call.ctx, stop)()
		result, err := sandbox.RunGit(brokerCtx, input.Command, s.shellScope.Checkout, s.git)
		report, code := sandbox.GitBrokerReport(input.Command, result, err)
		turn.recordShellToolOutcome(call.input, shellToolOutcome{result: hostResult{output: report, exit: code}})
		call.answer(shellToolResult{text: report})
	case sandbox.DenyCommit:
		refuse(sandbox.DeclinedGit(input.Command), sandbox.GitWriteDeclinedReason)
	case sandbox.RefuseCommit:
		refuse(sandbox.CommitRefusal(), sandbox.CommitRefusedReason)
	default:
		if turn.approvals == nil {
			refuse(fmt.Sprintf("%s\nCommand: %q", runtime.ApprovalsDisabled, input.Command), runtime.ApprovalsDisabled)
			return
		}
		refuse(fmt.Sprintf("Better Orchestrator did not run the command: it needs the user's approval, because it may use the network "+
			"or the iOS Simulator, or leave the worktree. Run it with OpenCode's own shell tool, which asks the user.\nCommand: %q", input.Command), "")
	}
}

// runShellToolInHostSandbox runs a call's command once in the host sandbox
// and answers the call with the result. The call ending (OpenCode stopped
// waiting or exited), the prompt's end and cancellation stop the command.
func (s *Session) runShellToolInHostSandbox(ctx context.Context, turn *turnUpdates, call shellToolCall, input shellInput, readOnly bool) {
	key := turn.nextShellToolRun()
	execute := s.hostExecution(input, readOnly)
	turn.hostRuns.Go(ctx, key, func(ctx context.Context, finish func() bool) {
		// The run's own context ends with the call's, also with a call
		// that ended before the run started.
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(call.ctx, cancel)()
		var run sandbox.CommandRun
		var err error
		if ctx.Err() == nil {
			run, err = execute(ctx)
		}
		stopped := ctx.Err() != nil
		if !finish() || stopped {
			call.answer(shellToolResult{text: "Better Orchestrator stopped the command before it finished.", isError: true})
			return
		}
		report, code := sandbox.HostReport(run, err)
		turn.recordShellToolOutcome(call.input, shellToolOutcome{result: hostResult{output: report, exit: code}})
		if !readOnly && turn.approvals != nil && sandbox.HostDenied(run, err) {
			// The host sandbox denial opens when OpenCode's own shell asks
			// for the same command (Session.requestPermission).
			turn.rememberDeniedRun(input, run, err)
			report += "If the command needs what Seatbelt denied, run it again with OpenCode's own shell tool: " +
				"the user decides whether it may run in OpenCode's sandbox, with the network.\n"
		}
		call.answer(shellToolResult{text: report})
	})
}

// shellToolOutcome is what the request history shows for a call of the
// shell tool: the result of a command that ran, or why it was refused.
// The call over MCP carries no ACP tool call ID, so an outcome waits under
// its input until OpenCode reports a finished call with that input.
type shellToolOutcome struct {
	key     string
	result  hostResult
	refusal string
}

func shellToolKey(input shellInput) string {
	return input.Command + "\x00" + input.Workdir
}

func (turn *turnUpdates) recordShellToolOutcome(input shellInput, outcome shellToolOutcome) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	outcome.key = shellToolKey(input)
	turn.shellToolOutcomes = append(turn.shellToolOutcomes, outcome)
}

// bindShellToolOutcome gives a finished call of the shell tool the oldest
// outcome recorded for its input: its result becomes the call's shown
// result, or its refusal the call's history entry.
func (turn *turnUpdates) bindShellToolOutcome(toolID string, input shellInput) {
	turn.reportMu.Lock()
	index := slices.IndexFunc(turn.shellToolOutcomes, func(outcome shellToolOutcome) bool { return outcome.key == shellToolKey(input) })
	if index < 0 {
		turn.reportMu.Unlock()
		return
	}
	outcome := turn.shellToolOutcomes[index]
	turn.shellToolOutcomes = slices.Delete(turn.shellToolOutcomes, index, index+1)
	if outcome.refusal == "" && outcome.result.output != "" {
		if turn.hostResults == nil {
			turn.hostResults = make(map[string]hostResult)
		}
		turn.hostResults[toolID] = outcome.result
	}
	turn.reportMu.Unlock()

	if outcome.refusal != "" {
		turn.refuse(toolID, outcome.refusal)
	}
}

// deniedRun is a run of the shell tool that Seatbelt denied something in,
// kept for the host sandbox denial of OpenCode's own call of the command.
type deniedRun struct {
	key string
	at  time.Time
	run sandbox.CommandRun
	err error
}

// deniedRunLifetime is how long a stored denial may open the host sandbox
// denial; a later request for the command runs it again.
const deniedRunLifetime = 2 * time.Minute

func deniedRunKey(input shellInput) string {
	return input.Command + "\x00" + filepath.Clean(input.directory())
}

func (turn *turnUpdates) rememberDeniedRun(input shellInput, run sandbox.CommandRun, err error) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.deniedRun = &deniedRun{key: deniedRunKey(input), at: time.Now(), run: run, err: err}
}

func (turn *turnUpdates) forgetDeniedRun() {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.deniedRun = nil
}

// takeDeniedRun forgets the stored denial and returns it when it belongs
// to this command and is recent. Every native shell request takes it, so
// only the next one can reuse it.
func (turn *turnUpdates) takeDeniedRun(input shellInput) (deniedRun, bool) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	denied := turn.deniedRun
	turn.deniedRun = nil
	if denied == nil || denied.key != deniedRunKey(input) || time.Since(denied.at) > deniedRunLifetime {
		return deniedRun{}, false
	}
	return *denied, true
}

// nextShellToolRun names a run of the shell tool among the turn's host
// sandbox runs, apart from the permission callback IDs.
func (turn *turnUpdates) nextShellToolRun() string {
	turn.shellToolRuns++
	return "shell-tool-" + strconv.Itoa(turn.shellToolRuns)
}
