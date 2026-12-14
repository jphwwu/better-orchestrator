package copilot

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	run        func(ctx context.Context, command string) gitOutcome
	server     *http.Server
	closeOnce  sync.Once

	mu sync.Mutex
	// request is the worker's running request, nil between two.
	request *gitToolRequest
	// running lets one call run at a time.
	running sync.Mutex
}

// gitToolRequest holds the calls of one request of the worker.
type gitToolRequest struct {
	context context.Context
	cancel  context.CancelFunc
	// observe receives the outcome of a call before Copilot does.
	observe func(callID, command string, outcome gitOutcome)
	// seen are the tool call IDs that arrived. Guarded by gitTool.mu.
	seen map[string]bool
	// open counts the calls that are not answered yet.
	open sync.WaitGroup
}

func startGitTool(run func(ctx context.Context, command string) gitOutcome) (*gitTool, error) {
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
		url: "http://" + listener.Addr().String() + "/mcp", token: base64.RawURLEncoding.EncodeToString(secret), run: run,
	}
	tool.server = &http.Server{Handler: tool, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = tool.server.Serve(listener) }()
	return tool, nil
}

// close stops the server and the call that runs. A session without the tool
// has a nil one.
func (t *gitTool) close() {
	if t == nil {
		return
	}
	t.closeOnce.Do(func() {
		t.mu.Lock()
		if t.request != nil {
			t.request.cancel()
		}
		t.request = nil
		t.mu.Unlock()
		_ = t.server.Close()
	})
}

// begin lets calls run for one request of the worker. The returned function
// ends that: later calls run nothing, the running one is stopped, and it
// returns once every call is answered. It can be called more than once.
func (t *gitTool) begin(observe func(callID, command string, outcome gitOutcome)) (end func()) {
	if t == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	request := &gitToolRequest{context: ctx, cancel: cancel, observe: observe, seen: map[string]bool{}}
	t.mu.Lock()
	t.request = request
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		if t.request == request {
			t.request = nil
		}
		t.mu.Unlock()
		cancel()
		request.open.Wait()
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
	// A browser page could reach a loopback port, and it names its origin.
	if len(r.Header.Values("Origin")) != 0 {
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, gitToolRequestLimit)).Decode(&request); err != nil {
		writeGitToolMessage(w, message{Error: &rpcError{Code: -32700, Message: "parse error"}})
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
		text, failed, answered := t.call(r.Context(), request.Params)
		defer answered()
		result = object{"content": []object{{"type": "text", "text": text}}, "isError": failed}
	default:
		response.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	if response.Error == nil {
		response.Result, _ = json.Marshal(result)
	}
	writeGitToolMessage(w, response)
}

func writeGitToolMessage(w http.ResponseWriter, response message) {
	response.JSONRPC = "2.0"
	data, _ := json.Marshal(response)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
	// The request of the worker may end right after the answer.
	_ = http.NewResponseController(w).Flush()
}

// The answers to a call that runs nothing.
const (
	gitCallUnreadable = "Better Orchestrator could not read the call and ran nothing. " + gitToolName + " takes one argument, command."
	gitCallUnnamed    = "Better Orchestrator ran nothing: the call carries no tool call ID."
	gitCallBetween    = "Better Orchestrator ran nothing: no request of this worker is running."
	gitCallRepeated   = "Better Orchestrator ran nothing: this tool call arrived before, and a call runs once."
	gitCallStopped    = "Better Orchestrator ran nothing: the request was stopped first."
)

// call runs one tools/call and returns its text. answered must be called once
// the answer is written.
func (t *gitTool) call(client context.Context, raw json.RawMessage) (text string, failed bool, answered func()) {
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
	request := t.request
	if request == nil {
		t.mu.Unlock()
		return gitCallBetween, true, none
	}
	if request.seen[params.Meta.ToolCallID] {
		t.mu.Unlock()
		return gitCallRepeated, true, none
	}
	request.seen[params.Meta.ToolCallID] = true
	request.open.Add(1)
	t.mu.Unlock()

	outcome := t.runInTurn(client, request, arguments.Command)
	request.observe(params.Meta.ToolCallID, arguments.Command, outcome)
	return outcome.report, outcome.refusal != "" || outcome.exitCode != 0, request.open.Done
}

// runInTurn runs a command once the calls before it ended. The end of the
// request and a Copilot that stopped waiting stop it.
func (t *gitTool) runInTurn(client context.Context, request *gitToolRequest, command string) gitOutcome {
	ctx, stop := context.WithCancel(request.context)
	defer stop()
	defer context.AfterFunc(client, stop)()

	t.running.Lock()
	defer t.running.Unlock()
	if ctx.Err() != nil {
		return gitOutcome{report: gitCallStopped, exitCode: 1, refusal: gitCallStopped}
	}
	return t.run(ctx, command)
}

// runGit runs a command of the Git tool through the service's broker, which
// alone decides what is allowed.
func (s *Session) runGit(ctx context.Context, command string) gitOutcome {
	if len(command) > maxGitCommand {
		reason := "the Git broker refused the command: it is too long; write the commit message to a file in $TMPDIR and use git commit -F"
		return gitOutcome{report: reason, exitCode: 1, refusal: reason}
	}
	result, err := sandbox.RunGit(ctx, command, s.checkout, s.git)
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
