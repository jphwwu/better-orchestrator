package copilot

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// The Git tool is how a writer stages, commits and merges: its shell cannot
// write Git metadata, and no answer to a permission request hands a command's
// result back to Copilot (docs/adr/0015). Copilot calls the MCP servers its
// client names in session/new and session/load, also with the sandbox on, and
// the result is the tool call's own.
const (
	gitToolServer = "better_orchestrator"
	gitToolName   = "worktree_git"
	// gitToolTitle is the name the model sees and the tool call's title
	// (measured).
	gitToolTitle = gitToolServer + "-" + gitToolName
)

// gitToolRequestLimit bounds one JSON-RPC message, maxGitCommand the command
// in it.
const (
	gitToolRequestLimit = 1 << 20
	maxGitCommand       = 4096
)

// gitToolLimits bound everything the Git tool waits for.
type gitToolLimits struct {
	// read is the time Copilot has to send a message, and write the time to
	// take the answer. The time a Git command takes counts for neither.
	read, write time.Duration
	// finish is how long the end of a request waits for a command that may
	// finish, which has the broker's own limit. canceled is how long a command
	// may go on after a cancel or while the service stops, and stop how long
	// the end waits for one that was stopped.
	finish, canceled, stop time.Duration
}

// defaultGitToolLimits are the limits of a new tool. Tests shorten them.
var defaultGitToolLimits = gitToolLimits{
	read: 10 * time.Second, write: 10 * time.Second, finish: sandbox.RunTimeout + 15*time.Second,
	canceled: 10 * time.Second, stop: 20 * time.Second,
}

// gitOutcome is what became of one call. refusal is why the broker ran
// nothing of it, or "".
type gitOutcome struct {
	report   string
	exitCode int
	refusal  string
}

// gitTool is the MCP server of one writer's Copilot process. It listens on a
// loopback port of its own and takes only requests with its random token,
// which reaches Copilot over the ACP pipe and is written nowhere else.
type gitTool struct {
	url, token string
	// host is the authority of url, the only one a request may name.
	host   string
	limits gitToolLimits
	// run runs a command line: the step of it that runs until ctx ends, and a
	// further one only until next does.
	run       func(ctx, next context.Context, command string) gitOutcome
	server    *http.Server
	closeOnce sync.Once

	mu sync.Mutex
	// request is the worker's running request, nil between two.
	request *gitToolRequest
	// unfinished is a request that ended while a command of it still ran.
	unfinished *gitToolRequest
	// seen are the tool call IDs that arrived in the life of the session.
	seen map[string]bool
	// running lets one call run at a time.
	running sync.Mutex
}

// gitToolRequest holds the calls of one request of the worker.
type gitToolRequest struct {
	context context.Context
	cancel  context.CancelFunc
	// next ends when nothing further may start.
	next context.Context
	// observe receives the outcome of a call before Copilot does.
	observe func(callID, command string, outcome gitOutcome)
	// open counts the admitted calls that are not answered yet, and idle
	// closes once the request is over and none is left. Guarded by gitTool.mu.
	open int
	idle chan struct{}
}

func startGitTool(run func(ctx, next context.Context, command string) gitOutcome) (*gitTool, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		_ = listener.Close()
		return nil, err
	}

	tool := &gitTool{
		url: "http://" + listener.Addr().String() + "/mcp", host: listener.Addr().String(), limits: defaultGitToolLimits,
		token: base64.RawURLEncoding.EncodeToString(secret), run: run, seen: map[string]bool{},
	}
	tool.server = &http.Server{Handler: tool, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = tool.server.Serve(listener) }()
	return tool, nil
}

// close stops the server. A command that runs goes on until its request ends.
// A session without the tool has a nil one.
func (t *gitTool) close() {
	if t == nil {
		return
	}
	t.closeOnce.Do(func() {
		t.mu.Lock()
		request := t.request
		t.mu.Unlock()
		t.refuseFurther(request)
		_ = t.server.Close()
	})
}

// begin lets calls run for one request of the worker. Once stop ends, the Git
// step that runs may finish within a bound and is stopped then, because Git
// that is stopped after it moved the branch leaves the index behind. No other
// step starts, also not of the same line.
func (t *gitTool) begin(stop context.Context, observe func(callID, command string, outcome gitOutcome)) *gitToolRequest {
	if t == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	context.AfterFunc(stop, func() { time.AfterFunc(t.limits.canceled, cancel) })
	request := &gitToolRequest{context: ctx, cancel: cancel, next: stop, observe: observe, idle: make(chan struct{})}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.request = request
	return request
}

// refuseFurther lets no further call into the request, also none that waits
// for its turn. It does not wait.
func (t *gitTool) refuseFurther(request *gitToolRequest) {
	if t == nil || request == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.request != request {
		return
	}
	t.request = nil
	if request.open == 0 {
		close(request.idle)
	}
}

// end ends the calls of the request and reports whether every one is
// answered. The command that runs may finish, unless it takes too long or its
// request was stopped (begin). Either way end waits for a bounded time; what
// it could not wait for, stillRuns tells.
func (t *gitTool) end(request *gitToolRequest) bool {
	if t == nil || request == nil {
		return true
	}
	t.refuseFurther(request)
	defer request.cancel()
	finish := time.NewTimer(t.limits.finish)
	defer finish.Stop()
	select {
	case <-request.idle:
		return true
	case <-finish.C:
	case <-request.context.Done():
	}

	request.cancel()
	stop := time.NewTimer(t.limits.stop)
	defer stop.Stop()
	select {
	case <-request.idle:
		return true
	case <-stop.C:
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.unfinished = request
	return false
}

// stillRuns reports whether a command outlived the end of its request.
func (t *gitTool) stillRuns() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unfinished == nil {
		return false
	}
	select {
	case <-t.unfinished.idle:
		return false
	default:
		return true
	}
}

// answered counts a call of the request as answered.
func (t *gitTool) answered(request *gitToolRequest) {
	t.mu.Lock()
	defer t.mu.Unlock()
	request.open--
	if request.open == 0 && t.request != request {
		close(request.idle)
	}
}

// mcpServers are the servers session/new and session/load name.
func (t *gitTool) mcpServers() []any {
	if t == nil {
		return []any{}
	}
	return []any{object{
		"type": "http", "name": gitToolServer, "url": t.url,
		"headers": []object{{"name": "Authorization", "value": "Bearer " + t.token}},
	}}
}

func (t *gitTool) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A call belongs to the request that runs when it arrives, not to one
	// that starts while its body is still on the way. Headers stretched over
	// two requests are not told apart: only Copilot's own process holds the
	// token, and the commands in its sandbox cannot reach localhost.
	t.mu.Lock()
	arrivedIn := t.request
	t.mu.Unlock()
	connection := http.NewResponseController(w)
	// The connection may still carry the limit of its last answer. The limit
	// for reading also holds for a body nobody wants, which the server reads
	// to its end before it answers; with the end of the body the server lifts
	// it.
	_ = connection.SetWriteDeadline(time.Time{})
	_ = connection.SetReadDeadline(time.Now().Add(t.limits.read))

	// A browser page could reach a loopback port. It names its origin, and
	// through a name of its own another host.
	if len(r.Header.Values("Origin")) != 0 || r.Host != t.host {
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
	// The whole body, so that nothing runs for a message that goes on.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gitToolRequestLimit))
	if err != nil || json.Unmarshal(body, &request) != nil {
		t.writeMessage(w, message{Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if len(request.ID) == 0 {
		// A notification: nothing to answer.
		w.WriteHeader(http.StatusAccepted)
		return
	}

	response := message{ID: request.ID}
	var result any
	switch request.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(request.Params, &params)
		if params.ProtocolVersion == "" {
			params.ProtocolVersion = "2025-06-18"
		}
		result = object{
			"protocolVersion": params.ProtocolVersion, "capabilities": object{"tools": object{}},
			"serverInfo": object{"name": "better-orchestrator", "version": "1"},
		}
	case "ping":
		result = object{}
	case "tools/list":
		result = object{"tools": []object{{
			"name": gitToolName, "description": sandbox.GitToolDescription,
			"inputSchema": object{
				"type": "object", "required": []string{"command"}, "additionalProperties": false,
				"properties": object{"command": object{"type": "string", "description": sandbox.GitToolCommandDescription}},
			},
		}}}
	case "tools/call":
		text, failed, answered := t.call(r.Context(), arrivedIn, request.Params)
		defer answered()
		result = object{"content": []object{{"type": "text", "text": text}}, "isError": failed}
	default:
		response.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	if response.Error == nil {
		response.Result, _ = json.Marshal(result)
	}
	t.writeMessage(w, response)
}

func (t *gitTool) writeMessage(w http.ResponseWriter, response message) {
	response.JSONRPC = "2.0"
	data, _ := json.Marshal(response)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	// A peer that takes no answer must not hold up the end of the request.
	connection := http.NewResponseController(w)
	_ = connection.SetWriteDeadline(time.Now().Add(t.limits.write))
	_, _ = w.Write(data)
	// The request of the worker may end right after the answer.
	_ = connection.Flush()
}

// The answers to a call that runs nothing.
const (
	gitCallUnreadable = "Better Orchestrator could not read the call and ran nothing. " + gitToolName + " takes one argument, command."
	gitCallUnnamed    = "Better Orchestrator ran nothing: the call carries no tool call ID."
	gitCallBetween    = "Better Orchestrator ran nothing: no request of this worker is running."
	gitCallRepeated   = "Better Orchestrator ran nothing: this tool call arrived before, and a call runs once."
	gitCallStopped    = "Better Orchestrator ran nothing: the request was stopped first."
)

// call runs one tools/call that arrived in request and returns its text.
// answered must be called once the answer is written.
func (t *gitTool) call(client context.Context, request *gitToolRequest, raw json.RawMessage) (text string, failed bool, answered func()) {
	none := func() {}
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      struct {
			ToolCallID string `json:"com.github.copilot/toolCallId"`
		} `json:"_meta"`
	}
	if !decode(raw, &params) || params.Name != gitToolName {
		return gitCallUnreadable, true, none
	}
	var arguments struct {
		Command string `json:"command"`
	}
	decoder := json.NewDecoder(bytes.NewReader(params.Arguments))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&arguments) != nil || strings.TrimSpace(arguments.Command) == "" {
		return gitCallUnreadable, true, none
	}
	if params.Meta.ToolCallID == "" {
		return gitCallUnnamed, true, none
	}

	t.mu.Lock()
	if t.seen[params.Meta.ToolCallID] {
		t.mu.Unlock()
		return gitCallRepeated, true, none
	}
	t.seen[params.Meta.ToolCallID] = true
	if request == nil || t.request != request {
		t.mu.Unlock()
		return gitCallBetween, true, none
	}
	request.open++
	t.mu.Unlock()

	outcome := t.runInTurn(client, request, arguments.Command)
	request.observe(params.Meta.ToolCallID, arguments.Command, outcome)
	return outcome.report, outcome.refusal != "" || outcome.exitCode != 0, func() { t.answered(request) }
}

// runInTurn runs a command once the calls before it ended, if its request
// still runs by then and Copilot still waits. Only the end of the request
// stops a command that runs.
func (t *gitTool) runInTurn(client context.Context, request *gitToolRequest, command string) gitOutcome {
	t.running.Lock()
	defer t.running.Unlock()
	t.mu.Lock()
	over := t.request != request
	t.mu.Unlock()
	if over || client.Err() != nil {
		return gitOutcome{report: gitCallStopped, exitCode: 1, refusal: gitCallStopped}
	}
	return t.run(request.context, request.next, command)
}

// runGit runs a command of the Git tool through the service's broker, which
// alone decides what is allowed.
func (s *Session) runGit(ctx, next context.Context, command string) gitOutcome {
	if len(command) > maxGitCommand {
		reason := "the Git broker refused the command: it is too long; write the commit message to a file in $TMPDIR and use git commit -F"
		return gitOutcome{report: reason, exitCode: 1, refusal: reason}
	}
	result, err := sandbox.RunGitUntil(ctx, next, command, s.checkout, s.git)
	report, exitCode := sandbox.GitBrokerReport(command, result, err)
	outcome := gitOutcome{report: report, exitCode: exitCode}

	var never *sandbox.CommitRefusedError
	var refused *sandbox.GitRefusedError
	if errors.As(err, &never) || errors.As(err, &refused) {
		outcome.refusal = err.Error()
		// Not every refusal of a line names what was refused.
		if write := sandbox.ShellGitWrite(command); !strings.Contains(outcome.refusal, "`") && write != "" {
			outcome.refusal = "the Git broker refused " + write + ": " + outcome.refusal
		}
	}
	return outcome
}
