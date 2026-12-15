package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/localmcp"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// The Git tool is how a writer stages, commits and merges: its shell cannot
// write Git metadata, and no answer to a permission request hands a command's
// result back to Copilot (docs/adr/0015). Copilot calls the MCP servers its
// client names in session/new and session/load, also with the sandbox on, and
// the result is the tool call's own.
const (
	gitToolServer = localmcp.Name
	gitToolName   = "worktree_git"
	// gitToolTitle is the name the model sees and the tool call's title
	// (measured).
	gitToolTitle = gitToolServer + "-" + gitToolName
)

const maxGitCommand = 4096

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
	localmcp.Server
	limits gitToolLimits
	// run runs a command line: the step of it that runs until ctx ends, and a
	// further one only until next does.
	run       func(ctx, next context.Context, command string) gitOutcome
	closeOnce sync.Once

	mu sync.Mutex
	// request is the worker's running request, nil between two.
	request *gitToolRequest
	// last is the request that runs or the one before (stillRuns).
	last *gitToolRequest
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
	tool := newGitTool(run)
	if err := tool.Start(); err != nil {
		return nil, err
	}
	return tool, nil
}

func newGitTool(run func(ctx, next context.Context, command string) gitOutcome) *gitTool {
	tool := &gitTool{limits: defaultGitToolLimits, run: run, seen: map[string]bool{}}
	tool.Server = localmcp.Server{
		Bind: tool.bindCall, ReadTimeout: tool.limits.read, WriteTimeout: tool.limits.write,
		Tools: []any{object{
			"name": gitToolName, "description": sandbox.GitToolDescription,
			"inputSchema": object{
				"type": "object", "required": []string{"command"}, "additionalProperties": false,
				"properties": object{"command": object{"type": "string", "description": sandbox.GitToolCommandDescription}},
			},
		}},
	}
	return tool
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
		t.Server.Close()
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
	t.request, t.last = request, request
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
	return false
}

// stillRuns reports whether a command of the last request still runs, also
// after its end gave up waiting.
func (t *gitTool) stillRuns() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last != nil && t.last.open > 0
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
	return []any{t.Entry()}
}

func (t *gitTool) bindCall() localmcp.Call {
	t.mu.Lock()
	request := t.request
	t.mu.Unlock()
	return func(ctx context.Context, raw json.RawMessage) localmcp.Result {
		text, failed, answered := t.call(ctx, request, raw)
		return localmcp.Result{Text: text, Failed: failed, Answered: answered}
	}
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
	if over || client.Err() != nil || request.next.Err() != nil {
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
