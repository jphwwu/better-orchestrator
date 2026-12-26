package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type controlRequest struct {
	ServerName string `json:"server_name"`
	Message    json.RawMessage
	Subtype    string
	ToolName   string `json:"tool_name"`
	ToolUseID  string `json:"tool_use_id"`
	Input      json.RawMessage
}

type controlDecision struct {
	Behavior     string          `json:"behavior"`
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
	Message      string          `json:"message,omitempty"`
}

type controlStream struct {
	context context.Context
	input   *os.File
	encoder *json.Encoder

	mu sync.Mutex
	// pending holds the answers to permission requests that wait for the
	// user.
	pending map[string]pendingAnswer
	// hostRuns ends the host sandbox runs in progress, by request ID.
	hostRuns sandbox.HostRuns
	// hostResults holds the host results sent to Claude, by request ID,
	// until the matching tool completes or Claude withdraws the request.
	hostResults map[string]hostToolResult
	// refusals holds why a command was refused without asking the user, by
	// tool use ID, until its tool result arrives.
	refusals map[string]string
	// withdrawn are the requests Claude Code withdrew; a host run that
	// ends after the withdrawal must not ask the user about them.
	withdrawn map[string]bool
	// reports are the display command's report files of this turn.
	reports []string
	closed  bool
	// sentNow are the messages sent into the running turn that Claude Code
	// has not echoed yet, by uuid.
	sentNow map[string]*pendingSendNow
	// turnEnded stops new sends after the last result or the end of output.
	turnEnded bool
	readDone  chan struct{}
	// heavySlot holds a heavy command's host sandbox run until a slot of
	// the machine-wide limit is free.
	heavySlot worker.HeavySlotGate
}

// pendingAnswer is what Claude Code receives once the user decides.
type pendingAnswer struct {
	allowed, denied controlDecision
	hostResult      *hostToolResult
}

type hostToolResult struct {
	itemID   string
	exitCode int
}

func newControlStream(ctx context.Context, cmd *exec.Cmd) (*controlStream, *os.File, error) {
	childInput, input, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open Claude Code control stream: %w", err)
	}

	// Return tool input byte for byte: the default encoder would rewrite
	// characters such as ">" as \u003e in an approved command.
	encoder := json.NewEncoder(input)
	encoder.SetEscapeHTML(false)
	stream := &controlStream{
		context: ctx, input: input, encoder: encoder,
		pending: make(map[string]pendingAnswer), withdrawn: make(map[string]bool),
		hostResults: make(map[string]hostToolResult), refusals: make(map[string]string),
		readDone: make(chan struct{}),
	}
	cmd.Stdin = childInput
	kill := cmd.Cancel
	cmd.Cancel = func() error {
		stream.denyPending()
		return kill()
	}

	return stream, childInput, nil
}

func (s *Session) readWritingTurn(scanner *bufio.Scanner, turn *turnUpdates, input *controlStream, task string, kill func() error) error {
	defer input.finishRead()
	turn.hostExit = input.takeHostExit
	turn.refusal = input.takeRefusal
	const initializeID = "initialize"
	init := map[string]any{"subtype": "initialize"}
	if len(s.launch.githubRead) > 0 {
		init["sdkMcpServers"] = []string{githubServer}
	}
	if err := input.send(map[string]any{
		"type": "control_request", "request_id": initializeID,
		"request": init,
	}); err != nil {
		return err
	}

	timer := time.AfterFunc(worker.StartupTimeout, func() { _ = kill() })
	defer timer.Stop()
	scanner.Buffer(make([]byte, 64<<10), streamRecordLimit)
	var bootstrapping, verified, prompted, turnVerified bool
	callbacks := make(map[string]bool)
	for scanner.Scan() {
		var event struct {
			streamEvent
			RequestID string `json:"request_id"`
			Request   controlRequest
			NumTurns  *int   `json:"num_turns"`
			IsReplay  bool   `json:"isReplay"`
			UUID      string `json:"uuid"`
			Response  struct {
				Subtype   string
				RequestID string `json:"request_id"`
			}
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			return errors.New("Claude Code returned an invalid stream event")
		}

		switch {
		case event.Type == "control_response" && event.Response.RequestID == initializeID:
			if bootstrapping || event.Response.Subtype != "success" {
				return errors.New("Claude Code rejected writing worker initialization")
			}

			// Claude Code 2.1 emits system/init at the start of a turn.
			// An empty, non-querying turn lets us verify it before sending the task.
			if err := input.send(map[string]any{
				"type": "user", "shouldQuery": false,
				"message": map[string]any{"role": "user", "content": []any{}},
			}); err != nil {
				return err
			}
			bootstrapping = true
		case event.Type == "system" && event.Subtype == "init":
			if !bootstrapping {
				return errors.New("Claude Code initialized the writing session before the control handshake")
			}
			if err := s.verifyWritingInit(event.streamEvent); err != nil {
				return err
			}

			verified = true
			turn.usage.apiKeySource = event.APIKeySource
			turnVerified = prompted
			if turnVerified {
				timer.Stop()
			}
			if s.ObserveModel != nil && event.Model != "" {
				s.ObserveModel(event.Model)
			}
		case bootstrapping && !prompted && event.Type == "result":
			if !verified || event.SessionID != s.id || event.IsError || event.Subtype != "success" || event.NumTurns == nil || *event.NumTurns != 0 {
				return errors.New("Claude Code did not complete the writing policy check without a model turn")
			}
			// A broken pipe can leave the task's delivery uncertain, even
			// before Claude Code confirms the policy for the real turn.
			turn.writerPrompted = s.role == worker.Writing
			if err := input.send(map[string]any{
				"type": "user", "message": map[string]string{"role": "user", "content": task},
			}); err != nil {
				return err
			}
			prompted = true
			detach := turn.steering.AttachMessage(input.sendNow)
			defer detach()
		case event.Type == "control_request" && event.Request.Subtype == "mcp_message" && len(s.launch.githubRead) > 0:
			if err := s.answerGitHubMCP(input, event.RequestID, event.Request, turnVerified && !turn.result.Seen); err != nil {
				return err
			}
		case event.Type == "control_request":
			if !turnVerified || turn.result.Seen || event.RequestID == "" || callbacks[event.RequestID] || event.Request.Subtype != "can_use_tool" {
				return errors.New("Claude Code returned an unexpected writing permission request")
			}

			callbacks[event.RequestID] = true
			// A callback can start a host or broker operation even if the
			// separate tool_use event never arrives.
			turn.startedTool = true
			if err := input.requestPermission(event.RequestID, event.Request, s.launch, turn.approvals); err != nil {
				return err
			}
		case event.Type == "control_cancel_request":
			input.withdraw(event.RequestID, turn.approvals)
		case event.Type == "user" && event.IsReplay:
			// --replay-user-messages echoes what Better Orchestrator wrote.
			input.sentNowReplayed(event.UUID, turn.steering)
		case !prompted && (event.Type == "assistant" || event.Type == "stream_event"):
			return errors.New("Claude Code began a model turn during the writing policy check")
		case turnVerified && event.SessionID == s.id:
			turn.observe(event.streamEvent)
			if event.Type == "result" && !input.endTurn() {
				// A message sent now starts another turn in this process;
				// its result is the request's.
				turn.nextTurn()
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read Claude Code stream: %w", err)
	}
	if !prompted {
		return errors.New("Claude Code exited without confirming the writing tool restrictions")
	}
	if !turnVerified {
		return errors.New("Claude Code did not confirm the writing tool restrictions for this request")
	}

	return nil
}

func (s *Session) verifyWritingInit(event streamEvent) error {
	tools := slices.Clone(event.Tools)
	slices.Sort(tools)

	switch {
	case event.SessionID != s.id:
		return errors.New("Claude Code confirmed a different writing session ID")
	case event.PermissionMode != s.expectedPermissionMode():
		return fmt.Errorf("Claude Code %s workers require permission mode %s; the CLI reported %q", s.role, s.expectedPermissionMode(), event.PermissionMode)
	case !slices.Equal(tools, s.expectedTools()):
		return fmt.Errorf("Claude Code did not confirm the writing tool restrictions; the CLI reported %q", tools)
	case event.MCPServers == nil:
		return errors.New("Claude Code did not confirm the writing worker's MCP restrictions")
	case !s.acceptsServers(event.MCPServers):
		return errors.New("Claude Code did not confirm the requested MCP servers for this worker")
	default:
		return nil
	}
}

func (s *controlStream) requestPermission(id string, request controlRequest, launch launcher, observer *runtime.ApprovalObserver) error {
	if request.ToolName == githubTool && len(launch.githubRead) > 0 {
		// The actual MCP call is checked again by the service with this worker's grant.
		return s.send(approvalResponse(id, controlDecision{Behavior: "allow", UpdatedInput: request.Input}))
	}
	if launch.role == worker.ReadOnly || launch.readOnlyScope != nil {
		return s.readOnlyPermission(id, request, launch)
	}
	checkout, scope := launch.checkout, launch.scope
	operation, ok := request.operation(checkout)
	if !ok {
		return s.send(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Operation unavailable to this worker"}))
	}
	switch request.route(checkout, scope) {
	case sandbox.Read:
		return s.send(approvalResponse(id, controlDecision{Behavior: "allow", UpdatedInput: request.Input}))
	case sandbox.DenyCommit:
		s.refuse(operation.ItemID, sandbox.GitWriteDeclinedReason)
		return s.send(approvalResponse(id, controlDecision{Behavior: "deny", Message: sandbox.DeclinedGit(operation.Command)}))
	case sandbox.RefuseCommit:
		s.refuse(operation.ItemID, sandbox.CommitRefusedReason)
		return s.send(approvalResponse(id, controlDecision{Behavior: "deny", Message: sandbox.CommitRefusal()}))
	case sandbox.Commit:
		result, err := sandbox.RunGit(s.context, operation.Command, checkout, launch.git)
		report, code := sandbox.GitBrokerReport(operation.Command, result, err)
		decision, displayErr := s.display(launch, report, code)
		if displayErr != nil {
			// The broker ran; the history shows its exit code, not the
			// denial that carries the report.
			decision = controlDecision{Behavior: "deny", Message: report}
			s.mu.Lock()
			s.hostResults[id] = hostToolResult{itemID: operation.ItemID, exitCode: code}
			s.mu.Unlock()
		}
		return s.send(approvalResponse(id, decision))
	case sandbox.HostSandbox:
		return s.runInHostSandbox(id, request, operation, launch, observer)
	}

	operation.OfferHostSandboxGrant(request.grantable(checkout, scope))
	message := "User denied"
	if !approvalsEnabled(observer) {
		message = runtime.ApprovalsDisabled
		s.refuse(operation.ItemID, runtime.ApprovalsDisabled)
	}
	return s.ask(id, operation, pendingAnswer{
		allowed: controlDecision{Behavior: "allow", UpdatedInput: request.Input},
		denied:  controlDecision{Behavior: "deny", Message: message},
	}, observer)
}

// approvalsEnabled reports whether a step can wait for the user's decision.
func approvalsEnabled(observer *runtime.ApprovalObserver) bool {
	return observer != nil && observer.Pending != nil
}

// ask waits for the user's decision when approvals are enabled.
func (s *controlStream) ask(id string, operation runtime.Operation, answer pendingAnswer, observer *runtime.ApprovalObserver) error {
	s.mu.Lock()
	if s.withdrawn[id] {
		s.mu.Unlock()
		return nil
	}
	if s.context.Err() != nil || s.closed {
		defer s.mu.Unlock()
		return s.write(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Request canceled"}))
	}
	if !approvalsEnabled(observer) {
		defer s.mu.Unlock()
		return s.writeAnswer(id, answer.denied, answer.hostResult)
	}
	s.pending[id] = answer
	s.mu.Unlock()

	observer.Pending(id, operation, func(decision runtime.Decision) error {
		return s.decide(id, decision == runtime.AllowOnce || decision == runtime.AllowGranted)
	})
	return nil
}

// runInHostSandbox runs a foreground Bash command once in the host sandbox
// without asking (ADR 0009) and answers Claude Code when it ends, so the
// turn's other events keep flowing meanwhile. Claude Code then runs the
// fixed display command, which shows the report with the command's exit
// status. If the command failed with a Seatbelt denial, a worker with
// approvals enabled can ask to run it again in Claude Code's profile.
// Git startup failures and ordinary failures reach the model as they ran.
// Cancellation or Claude Code's withdrawal ends the run without an answer.
func (s *controlStream) runInHostSandbox(id string, request controlRequest, operation runtime.Operation, launch launcher, observer *runtime.ApprovalObserver) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.context.Err() != nil || s.closed {
		return s.write(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Request canceled"}))
	}

	s.hostRuns.Go(s.context, id, func(ctx context.Context, finish func() bool) {
		run, err := s.heavySlot.Run(ctx, launch.hostDirs.Command(operation.Command, launch.checkout), sandbox.RunCommand)
		if !finish() {
			return
		}

		report, code := sandbox.HostReport(run, err)
		gitUnavailable := err == nil && hostGitUnavailable(operation.Command, run)
		if gitUnavailable {
			report += "[Git is unavailable. Check the service's PATH and selected Xcode or Command Line Tools.\n" +
				"The command may already have changed the worktree.]\n"
		}
		var result *hostToolResult
		if err == nil && !run.Canceled {
			result = &hostToolResult{itemID: operation.ItemID, exitCode: run.ExitCode}
		}

		first, displayErr := s.display(launch, report, code)
		if displayErr != nil {
			log.Printf("Claude Code worker in %s: %v", launch.checkout, displayErr)
			first = controlDecision{Behavior: "deny", Message: report}
		}
		if gitUnavailable || !sandbox.HostDenied(run, err) {
			if err := s.sendHostAnswer(id, first, result); err != nil {
				log.Printf("Claude Code worker in %s: %v", launch.checkout, err)
			}
			return
		}

		fallback := runtime.HostSandboxDenial(operation, claudeCodeSandbox, run, err, code)
		fallback.OfferHostSandboxGrant(request.grantable(launch.checkout, launch.scope))
		if err := s.ask(id, fallback, pendingAnswer{
			allowed:    controlDecision{Behavior: "allow", UpdatedInput: request.Input},
			denied:     first,
			hostResult: result,
		}, observer); err != nil {
			log.Printf("Claude Code worker in %s: %v", launch.checkout, err)
		}
	})
	return nil
}

// hostGitUnavailable identifies Git startup failures. Keep the first result
// because a preceding shell step may have changed the worktree.
func hostGitUnavailable(command string, run sandbox.CommandRun) bool {
	if run.ExitCode == 0 || !sandbox.MentionsGit(command) {
		return false
	}
	for line := range strings.SplitSeq(run.Stderr, "\n") {
		switch {
		case line == "git: command not found",
			strings.HasSuffix(line, ": command not found: git"),
			strings.HasSuffix(line, ": git: command not found"),
			line == "env: git: No such file or directory",
			strings.HasPrefix(line, `xcrun: error: unable to find utility "git"`),
			strings.HasPrefix(line, "xcrun: error: missing DEVELOPER_DIR path:"),
			strings.HasPrefix(line, "xcrun: error: invalid DEVELOPER_DIR path:"),
			strings.HasPrefix(line, "xcrun: error: invalid active developer path"),
			strings.HasPrefix(line, "xcode-select: note: No developer tools were found"):
			return true
		}
	}
	return false
}

func (s *controlStream) sendHostAnswer(id string, decision controlDecision, result *hostToolResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.withdrawn[id] || s.closed || s.context.Err() != nil {
		return nil
	}

	return s.writeAnswer(id, decision, result)
}

// writeAnswer runs with s.mu held, so a tool result arriving after the
// response can already read the recorded host exit code.
func (s *controlStream) writeAnswer(id string, decision controlDecision, result *hostToolResult) error {
	if err := s.write(approvalResponse(id, decision)); err != nil {
		return err
	}
	if result != nil {
		s.hostResults[id] = *result
	}

	return nil
}

// refuse remembers why a command was refused without asking the user, until
// its tool result arrives.
func (s *controlStream) refuse(itemID, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals[itemID] = reason
}

func (s *controlStream) takeRefusal(itemID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	reason := s.refusals[itemID]
	delete(s.refusals, itemID)
	return reason
}

func (s *controlStream) takeHostExit(itemID string) *int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, result := range s.hostResults {
		if result.itemID == itemID {
			delete(s.hostResults, id)
			return &result.exitCode
		}
	}

	return nil
}

// claudeCodeSandbox describes Claude Code's own sandbox, in which a command
// the user allows runs.
const claudeCodeSandbox = "Claude Code's own sandbox: with the network, the iOS Simulator and read access to your files; " +
	"writes scoped to the assigned worktree, private runtime files and Claude Code session storage"

// display returns the answer that makes Claude Code show report as the
// command's result: an allow whose input is a fixed display command, built
// only from Better Orchestrator's report file and the exit status, which
// prints the report and exits with that status (ADR 0009). The report
// directory is writable neither by Claude Code's sandbox nor by the host
// sandbox.
func (s *controlStream) display(launch launcher, report string, code int) (controlDecision, error) {
	if launch.reports == "" {
		return controlDecision{}, errors.New("this worker has no report directory")
	}
	file, err := os.CreateTemp(launch.reports, "report-*.txt")
	if err != nil {
		return controlDecision{}, fmt.Errorf("write the command's report: %w", err)
	}
	s.mu.Lock()
	s.reports = append(s.reports, file.Name())
	s.mu.Unlock()
	_, err = file.WriteString(report)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return controlDecision{}, fmt.Errorf("write the command's report: %w", err)
	}

	input, err := json.Marshal(map[string]string{
		"command":     fmt.Sprintf("/bin/cat -- '%s'; exit %d", file.Name(), sandbox.ExitStatus(code)),
		"description": "Show Better Orchestrator's result of the command",
	})
	if err != nil {
		return controlDecision{}, err
	}
	return controlDecision{Behavior: "allow", UpdatedInput: input}, nil
}

// route decides where a Bash command runs (sandbox.RouteRuntimeShell). Each
// foreground Bash command starts at the worktree root.
func (r controlRequest) route(checkout string, scope *sandbox.Scope) sandbox.Verdict {
	if r.ToolName != "Bash" {
		return sandbox.Ask
	}

	var input struct {
		Command    string
		Background bool `json:"run_in_background"`
	}
	if json.Unmarshal(r.Input, &input) != nil {
		return sandbox.Ask
	}

	return sandbox.RouteRuntimeShell(input.Command, checkout, scope, !input.Background)
}

// grantable parses a Bash command a grant could cover, or says why none
// can. Each Bash command starts in the worktree. Background commands cannot
// use a grant.
func (r controlRequest) grantable(checkout string, scope *sandbox.Scope) (sandbox.Invocation, error) {
	if r.ToolName != "Bash" {
		return sandbox.Invocation{}, errors.New("only shell commands can be allowed for the worker")
	}
	if scope == nil {
		return sandbox.Invocation{}, errors.New(sandbox.ReasonUnknownSandbox)
	}
	var input struct {
		Command    string
		Background bool `json:"run_in_background"`
	}
	if json.Unmarshal(r.Input, &input) != nil {
		return sandbox.Invocation{}, errors.New("the command could not be read")
	}
	if input.Background {
		return sandbox.Invocation{}, errors.New(sandbox.ReasonBackground)
	}
	return sandbox.GrantableRuntimeShell(input.Command, checkout, *scope)
}

func (r controlRequest) operation(checkout string) (runtime.Operation, bool) {
	if r.ToolUseID == "" {
		return runtime.Operation{}, false
	}

	operation := runtime.Operation{ItemID: r.ToolUseID}
	switch r.ToolName {
	case "Bash":
		var input struct {
			Command, Description string
			Background           bool `json:"run_in_background"`
		}
		if json.Unmarshal(r.Input, &input) != nil || strings.TrimSpace(input.Command) == "" {
			return runtime.Operation{}, false
		}

		operation.Kind, operation.Command, operation.Cwd = "command", input.Command, checkout
		operation.Purpose = input.Description
		if operation.Purpose == "" {
			operation.Purpose = "No reason supplied by Claude Code"
		}
		operation.Rights = "Run once in " + claudeCodeSandbox
		if input.Background {
			operation.Rights += ". Claude Code may run this command in the background"
		}
	case "Edit", "Write":
		change, ok := r.fileChange(checkout)
		if !ok {
			return runtime.Operation{}, false
		}

		operation.Kind = "file change"
		operation.Purpose = "Claude Code requested permission to " + strings.ToLower(r.ToolName) + " this file"
		operation.Rights = "Apply this change once inside the assigned worktree"
		operation.Changes = []runtime.FileChange{change}
	default:
		return runtime.Operation{}, false
	}

	return operation, true
}

func (r controlRequest) fileChange(checkout string) (runtime.FileChange, bool) {
	var input struct {
		Path       string  `json:"file_path"`
		Content    *string `json:"content"`
		Old        *string `json:"old_string"`
		New        *string `json:"new_string"`
		ReplaceAll bool    `json:"replace_all"`
	}
	if json.Unmarshal(r.Input, &input) != nil || input.Path == "" {
		return runtime.FileChange{}, false
	}
	path := input.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(checkout, path)
	}
	if !isWithin(checkout, path) {
		return runtime.FileChange{}, false
	}

	change := runtime.FileChange{Path: path}
	switch {
	case r.ToolName == "Write" && input.Content != nil:
		change.Kind.Type = "Write full contents"
		change.Diff = "+" + strings.ReplaceAll(*input.Content, "\n", "\n+")
	case r.ToolName == "Edit" && input.Old != nil && input.New != nil:
		change.Kind.Type = "Edit one occurrence"
		if input.ReplaceAll {
			change.Kind.Type = "Edit all occurrences"
		}
		change.Diff = "-" + strings.ReplaceAll(*input.Old, "\n", "\n-") + "\n+" + strings.ReplaceAll(*input.New, "\n", "\n+")
	default:
		return runtime.FileChange{}, false
	}

	return change, true
}

func (s *controlStream) withdraw(id string, observer *runtime.ApprovalObserver) {
	s.mu.Lock()
	s.withdrawn[id] = true
	_, pending := s.pending[id]
	delete(s.pending, id)
	delete(s.hostResults, id)
	s.hostRuns.Cancel(id)
	s.mu.Unlock()

	if pending && observer != nil && observer.Resolved != nil {
		observer.Resolved(id)
	}
}

func (s *controlStream) decide(id string, allowed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	answer, pending := s.pending[id]
	if !pending || s.context.Err() != nil {
		return errors.New("Claude Code approval is no longer pending")
	}
	delete(s.pending, id)

	if allowed {
		return s.writeAnswer(id, answer.allowed, nil)
	}

	return s.writeAnswer(id, answer.denied, answer.hostResult)
}

func (s *controlStream) denyPending() {
	s.mu.Lock()
	hadPending := len(s.pending) != 0
	for id := range s.pending {
		_ = s.write(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Request canceled"}))
		delete(s.pending, id)
	}
	s.mu.Unlock()

	if hadPending {
		// Give the CLI a bounded opportunity to consume the denial before SIGKILL.
		time.Sleep(100 * time.Millisecond)
	}
}

func approvalResponse(id string, decision controlDecision) map[string]any {
	return map[string]any{
		"type":     "control_response",
		"response": map[string]any{"subtype": "success", "request_id": id, "response": decision},
	}
}

func (s *controlStream) send(value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(value)
}

func (s *controlStream) write(value any) error {
	return s.writeBefore(context.Background(), value)
}

// close ends the host sandbox runs in progress, waits for them, and
// removes the turn's report files. It may be called more than once.
func (s *controlStream) close() {
	s.mu.Lock()
	s.closed = true
	s.hostRuns.CancelAll()
	s.mu.Unlock()
	s.hostRuns.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.pending)
	clear(s.hostResults)
	clear(s.refusals)
	_ = s.input.Close()
	for _, report := range s.reports {
		_ = os.Remove(report)
	}
	s.reports = nil
}

// readOnlyPermission answers a read-only worker's permission request. A
// read-only worker has no shell: a foreground Bash command the dependency
// cache rule accepts (sandbox.DependencyCacheCommand) runs in the read-only
// host sandbox, and its output reaches the model as the denial message;
// every other command and every other tool request is refused without
// asking.
func (s *controlStream) readOnlyPermission(id string, request controlRequest, launch launcher) error {
	operation, ok := request.operation(launch.checkout)
	if !ok || request.ToolName != "Bash" || launch.readOnlyScope == nil {
		return s.send(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Operation unavailable to this worker"}))
	}
	var input struct {
		Background bool `json:"run_in_background"`
	}
	_ = json.Unmarshal(request.Input, &input)
	_, _, err := sandbox.DependencyCacheCommand(operation.Command, launch.checkout, *launch.readOnlyScope)
	if err == nil && input.Background {
		err = errors.New(sandbox.ReasonBackground)
	}
	if err != nil {
		s.refuse(operation.ItemID, err.Error())
		return s.send(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Better Orchestrator refused the command: " + err.Error()}))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.context.Err() != nil || s.closed {
		return s.write(approvalResponse(id, controlDecision{Behavior: "deny", Message: "Request canceled"}))
	}
	s.hostRuns.Go(s.context, id, func(ctx context.Context, finish func() bool) {
		run, err := sandbox.RunDependencyCacheCommand(ctx, operation.Command, launch.checkout, *launch.readOnlyScope)
		if !finish() {
			return
		}
		report, code := sandbox.HostReport(run, err)
		var result *hostToolResult
		if err == nil && !run.Canceled {
			result = &hostToolResult{itemID: operation.ItemID, exitCode: run.ExitCode}
		}
		message := fmt.Sprintf("Better Orchestrator ran the command in its read-only host sandbox: exit code %d.\n%s", code, report)
		if err := s.sendHostAnswer(id, controlDecision{Behavior: "deny", Message: message}, result); err != nil {
			log.Printf("Claude Code worker in %s: %v", launch.checkout, err)
		}
	})
	return nil
}
