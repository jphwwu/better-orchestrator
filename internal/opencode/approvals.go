package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

type permissionOption struct {
	Kind string `json:"kind"`
	ID   string `json:"optionId"`
}

type approvalCall[Input comparable] struct {
	input      Input
	callbackID string
	closed     bool
	// automatic marks a call answered without asking the user; it has no
	// approval to resolve.
	automatic bool
	// held marks a call whose command runs in the host sandbox while
	// OpenCode waits for the permission answer. A changed input closes it
	// as changed, so no approval opens under the command that ran.
	held, changed bool
}

// shellInput is the input of an OpenCode 2.4.1 shell tool call. Its schema
// is {command, workdir, timeout, background, description}; the ACP adapter
// adds cwd when the model names no directory, and the tool itself runs in
// workdir when both are present.
type shellInput struct {
	Command     string `json:"command"`
	Description string `json:"description"`
	Cwd         string `json:"cwd"`
	Workdir     string `json:"workdir"`
	Timeout     int    `json:"timeout"`
	Background  bool   `json:"background"`
}

// directory is the directory OpenCode runs the command in.
func (input shellInput) directory() string {
	if input.Workdir != "" {
		return input.Workdir
	}

	return input.Cwd
}

// fetchInput is the target of a web fetch tool call. OpenCode 2.4.1's webfetch
// schema is {url, format, timeout}; format defaults to markdown.
type fetchInput struct {
	URL    string `json:"url"`
	Format string `json:"format"`
}

func (s *Session) requestPermission(ctx context.Context, event message, turn *turnUpdates) error {
	var request struct {
		SessionID string             `json:"sessionId"`
		ToolCall  toolCall           `json:"toolCall"`
		Options   []permissionOption `json:"options"`
	}
	decodeErr := json.Unmarshal(event.Params, &request)
	allow, deny := onceOptions(request.Options)
	reply := func(ctx context.Context, option string) error {
		outcome := object{"outcome": "cancelled"}
		if option != "" {
			outcome = object{"outcome": "selected", "optionId": option}
		}
		return s.send(ctx, message{ID: event.ID, Result: marshal(object{"outcome": outcome})})
	}
	answer := func(option string) error { return reply(ctx, option) }
	if turn != nil && turn.canceled {
		// The request was canceled: nothing runs and nobody is asked.
		return answer("")
	}
	if decodeErr != nil || turn == nil || request.SessionID != s.sessionID {
		if turn != nil {
			reason := "its permission request is for another session"
			if decodeErr != nil {
				reason = "its permission request could not be read: " + decodeErr.Error()
			}
			turn.deniedTool(request.ToolCall, request.ToolCall.Title, denialRefused, reason)
		}
		return answer(deny)
	}
	answer = turn.trackPermission(ctx, string(event.ID), request.ToolCall.Title, reply)

	callbackID := string(event.ID)
	if turn.callbackIDs[callbackID] {
		s.retired.Store(true)
		return errors.New("OpenCode repeated an ACP permission callback ID")
	}
	turn.callbackIDs[callbackID] = true

	tool := request.ToolCall
	// decline answers a step that only an approval could have allowed and
	// tells the model why; protocol anomalies are denied without a report.
	// Every denial records its reason, so the error of a stopped turn names it.
	decline := func() error {
		target := tool.Title
		if tool.Name == "webfetch" {
			if input, ok := tool.fetchOperation(); ok {
				target = input.URL
			}
		}
		if turn.approvals == nil {
			turn.addToolReport(fmt.Sprintf("%s\nTool: %q\nOperation: %q", runtime.ApprovalsDisabled, tool.Name, target))
			turn.refuse(tool.ID, runtime.ApprovalsDisabled)
			turn.deniedTool(tool, target, denialDeclined, runtime.ApprovalsDisabled)
		} else {
			turn.deniedTool(tool, target, denialRefused,
				"it is outside what OpenCode allows itself, and Better Orchestrator offers no approval for it")
		}
		return answer(deny)
	}
	if !s.private {
		if tool.Name == "shell" && s.readOnlyScope != nil {
			return s.readOnlyShell(ctx, turn, tool, callbackID, allow, deny, answer)
		}
		turn.deniedTool(tool, tool.Title, denialRefused, "this worker is read-only and has no such tool")
		return answer(deny)
	}
	if tool.Name == "webfetch" {
		if turn.approvals == nil {
			return decline()
		}
		return requestFetchPermission(turn, tool, callbackID, allow, deny, answer)
	}

	if tool.Name != "shell" {
		// Edits outside what OpenCode allows itself would need an approval.
		return decline()
	}
	call, found := turn.shellCalls[tool.ID]
	input, valid := tool.shellOperation()
	if reason := mismatchReason(valid, tool, call, found, input, allow, deny, "command"); reason != "" {
		turn.denied(tool.ID, tool.Title, denialRefused, reason)
		return answer(deny)
	}

	denied, reuse := turn.takeDeniedRun(input)
	verdict, validDirectory := s.shellVerdict(input)
	if verdict == sandbox.HostSandbox && s.hostDirs.Root == "" {
		verdict = sandbox.Ask
	}
	operation := shellOperation(tool.ID, input)
	if verdict != sandbox.Ask {
		call.automatic, call.held = true, verdict == sandbox.HostSandbox
		turn.shellCalls[tool.ID] = call
		switch verdict {
		case sandbox.Read:
			return answer(allow)
		case sandbox.HostSandbox:
			request := hostRequest{
				toolID: tool.ID, callbackID: callbackID, input: input, operation: operation,
				answer: answer, allow: allow, deny: deny,
			}
			if reuse {
				// The shell tool already ran it and sent the model here.
				return s.finishHostRun(hostOutcome{
					hostRequest: request, run: denied.run, err: denied.err, reused: true, finish: func() bool { return true },
				}, turn)
			}
			s.runInHostSandbox(ctx, turn, request)
			return nil
		case sandbox.Commit:
			report, result := sandbox.RunGitWithResult(ctx, input.Command, s.shellScope.Checkout, s.git)
			turn.addHostResult(tool.ID, report, hostResult{output: result.Output, exit: result.ExitCode})
			turn.denied(tool.ID, input.Command, denialGitBroker, "it ran in the Git broker instead of OpenCode, and its result went to the model")
		case sandbox.DenyCommit:
			turn.addToolReport(sandbox.DeclinedGit(input.Command))
			turn.refuse(tool.ID, sandbox.GitWriteDeclinedReason)
			turn.denied(tool.ID, input.Command, denialDeclined, sandbox.GitWriteDeclinedReason)
		case sandbox.RefuseCommit:
			turn.addToolReport(sandbox.CommitRefusal())
			turn.refuse(tool.ID, sandbox.CommitRefusedReason)
			turn.denied(tool.ID, input.Command, denialRefused, sandbox.CommitRefusedReason)
		}
		return answer(deny)
	}

	if !validDirectory {
		turn.denied(tool.ID, input.Command, denialRefused,
			fmt.Sprintf("its directory %q is not inside the worktree", input.directory()))
		return answer(deny)
	}
	if turn.approvals == nil {
		return decline()
	}

	call.callbackID = callbackID
	turn.shellCalls[tool.ID] = call
	operation.OfferHostSandboxGrant(s.grantable(input))

	turn.approvals.Pending(callbackID, operation, func(decision runtime.Decision) error {
		if decision == runtime.AllowOnce || decision == runtime.AllowGranted {
			return answer(allow)
		}

		turn.denied(tool.ID, input.Command, denialDeclined, "the user declined it")
		return answer(deny)
	})
	return nil
}

// shellVerdict decides where a shell command runs (sandbox.RouteRuntimeShell) and
// reports whether its directory lies in the worktree. OpenCode would move a
// foreground command with a timeout to the background once the timeout
// expires, so such a command never runs in OpenCode without asking. If it
// would otherwise be a read or run in the host sandbox, Better Orchestrator
// runs it in the host sandbox in the foreground until it ends, bounded by
// the host sandbox's own limit. That is what happens to a command without a
// timeout too, which OpenCode would move to the background after its
// default timeout.
func (s *Session) shellVerdict(input shellInput) (sandbox.Verdict, bool) {
	validDirectory := s.validShellDirectory(input.directory())
	foreground := validDirectory && !input.Background
	verdict := sandbox.RouteRuntimeShell(input.Command, input.directory(), s.shellScope, foreground && input.Timeout == 0)
	if verdict == sandbox.Ask && foreground && input.Timeout != 0 {
		if untimed := sandbox.RouteRuntimeShell(input.Command, input.directory(), s.shellScope, true); untimed == sandbox.Read || untimed == sandbox.HostSandbox {
			verdict = sandbox.HostSandbox
		}
	}
	return verdict, validDirectory
}

// openCodeSandbox describes OpenCode's own sandbox, in which a command the
// user allows runs.
const openCodeSandbox = "OpenCode's own sandbox: with the network, the iOS Simulator and read access to your files; " +
	"writes scoped to the assigned worktree and private runtime state"

// shellOperation is the review of a shell command that runs in OpenCode's
// own sandbox once the user allows it.
func shellOperation(id string, input shellInput) runtime.Operation {
	purpose := input.Description
	if purpose == "" {
		purpose = "No reason supplied by OpenCode"
	}
	operation := runtime.Operation{
		ItemID: id, Kind: "command", Command: input.Command, Cwd: input.directory(), Purpose: purpose,
		Rights: "Run once in " + openCodeSandbox,
	}
	switch {
	case input.Background:
		operation.Rights += "; the command runs in the background and the worker continues without waiting for it"
		if input.Timeout != 0 {
			operation.Rights += fmt.Sprintf(" until it is stopped after %d ms", input.Timeout)
		}
	case input.Timeout != 0:
		operation.Rights += fmt.Sprintf("; after %d ms OpenCode moves the command to the background, where it keeps running", input.Timeout)
	}
	return operation
}

// grantable parses a shell command a grant could cover, or says why none
// can. Background commands and commands OpenCode may move to the background
// cannot use a grant: OpenCode would run them past the user's look.
func (s *Session) grantable(input shellInput) (sandbox.Invocation, error) {
	switch {
	case s.shellScope == nil:
		return sandbox.Invocation{}, errors.New(sandbox.ReasonUnknownSandbox)
	case input.Background:
		return sandbox.Invocation{}, errors.New(sandbox.ReasonBackground)
	case input.Timeout != 0:
		return sandbox.Invocation{}, fmt.Errorf("OpenCode moves the command to the background after its timeout of %d ms", input.Timeout)
	}
	return sandbox.GrantableRuntimeShell(input.Command, input.directory(), *s.shellScope)
}

// webFetchRights states what allowing one web fetch covers. OpenCode follows
// redirects without asking again; the worker configuration blocks only hops
// to localhost and literal non-public addresses (nonPublicWebFetchDenials).
const webFetchRights = "Fetch this URL once and return its contents to the conversation. " +
	"OpenCode follows up to 10 redirects, also to other hosts, without asking again. " +
	"Redirects to localhost and to literal loopback, private, link-local or reserved IP addresses are blocked; " +
	"host names are not resolved, so a name that points to a private address is not blocked"

// requestFetchPermission offers a one-time decision for a web fetch, matched
// against the operation the session displayed for this tool call.
func requestFetchPermission(
	turn *turnUpdates, tool toolCall, callbackID, allow, deny string, answer func(string) error,
) error {
	call, found := turn.fetchCalls[tool.ID]
	input, valid := tool.fetchOperation()
	if reason := mismatchReason(valid, tool, call, found, input, allow, deny, "web fetch"); reason != "" {
		turn.deniedTool(tool, tool.Title, denialRefused, reason)
		return answer(deny)
	}

	call.callbackID = callbackID
	turn.fetchCalls[tool.ID] = call
	format := input.Format
	if format == "" {
		format = "markdown"
	}
	operation := runtime.Operation{
		ItemID: tool.ID, Kind: "web fetch", Command: input.URL, Purpose: "Return the page as " + format,
		Rights: webFetchRights,
	}

	turn.approvals.Pending(callbackID, operation, func(decision runtime.Decision) error {
		// A web fetch offers no grant; only a one-time allow fetches.
		if decision == runtime.AllowOnce {
			return answer(allow)
		}

		turn.deniedTool(tool, input.URL, denialDeclined, "the user declined it")
		return answer(deny)
	})
	return nil
}

func onceOptions(options []permissionOption) (allow, deny string) {
	ids := make(map[string]bool, len(options))
	for _, option := range options {
		if option.ID == "" || ids[option.ID] {
			return "", ""
		}
		ids[option.ID] = true

		switch option.Kind {
		case "allow_once":
			if allow != "" {
				return "", ""
			}
			allow = option.ID
		case "reject_once":
			if deny != "" {
				return "", ""
			}
			deny = option.ID
		}
	}

	return allow, deny
}

func (s *Session) validShellDirectory(cwd string) bool {
	resolved, err := filepath.EvalSymlinks(cwd)
	return err == nil && isWithin(s.checkout, resolved)
}

func (tool toolCall) shellOperation() (shellInput, bool) {
	var input shellInput
	if tool.Kind != "execute" || json.Unmarshal(tool.RawInput, &input) != nil ||
		strings.TrimSpace(input.Command) == "" || input.Command != tool.Title || !filepath.IsAbs(input.directory()) {
		return shellInput{}, false
	}

	return input, true
}

// fetchOperation validates a web fetch target as an absolute http(s) URL.
func (tool toolCall) fetchOperation() (fetchInput, bool) {
	var input fetchInput
	if json.Unmarshal(tool.RawInput, &input) != nil {
		return fetchInput{}, false
	}

	parsed, err := url.Parse(input.URL)
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fetchInput{}, false
	}

	return input, true
}

func (turn *turnUpdates) observeFetch(tool toolCall) {
	input, valid := tool.fetchOperation()
	observeApproval(turn.approvals, turn.fetchCalls, tool, input, valid, nil)
}

func (turn *turnUpdates) observeShell(tool toolCall) *int {
	var output struct {
		Metadata struct {
			Exit *int `json:"exit"`
		} `json:"metadata"`
	}
	if tool.Status == "completed" || tool.Status == "failed" {
		_ = json.Unmarshal(tool.RawOutput, &output)
	}

	input, valid := tool.shellOperation()
	observeApproval(turn.approvals, turn.shellCalls, tool, input, valid, output.Metadata.Exit)
	return output.Metadata.Exit
}

func observeApproval[Input comparable](
	observer *runtime.ApprovalObserver, calls map[string]approvalCall[Input], tool toolCall, input Input, valid bool, exit *int,
) {
	call := calls[tool.ID]
	switch tool.Status {
	case "in_progress":
		if (call.callbackID != "" || call.held) && !call.closed && (!valid || input != call.input) {
			if call.callbackID != "" && observer != nil {
				observer.Changed(tool.ID)
			}
			call.closed, call.changed = true, true
		}
		if !call.closed && valid {
			call.input = input
		}
	case "completed", "failed":
		if call.callbackID != "" && !call.closed && observer != nil {
			var output struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(tool.RawOutput, &output)
			result := tool.Status
			if output.Error == "The user declined this tool call" {
				result = "declined"
			}

			observer.Resolved(call.callbackID)
			observer.Completed(tool.ID, result, exit)
		}
		call.closed = true
	default:
		return
	}

	calls[tool.ID] = call
}

// shellScope describes what a writing worker's sandbox confines. writable
// are the directories the worker's commands can write besides the
// checkout: the runtime directory and the host sandbox's private
// directories, where a program could have been planted. A scope that
// cannot be resolved disables automatic execution.
func shellScope(policy WorkerPolicy, environment []string, writable ...string) *sandbox.Scope {
	checkout, err := filepath.EvalSymlinks(policy.Checkout)
	if err != nil {
		return nil
	}
	var private []string
	for _, directory := range writable {
		if directory == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(directory)
		if err != nil {
			return nil
		}
		private = append(private, resolved)
	}

	var entries []string
	for _, entry := range environment {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			entries = filepath.SplitList(path)
		}
	}
	lookup := func(name string) (string, error) {
		for _, dir := range entries {
			if executable, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return executable, nil
			}
		}
		return "", exec.ErrNotFound
	}

	return &sandbox.Scope{
		GitWritePolicy: policy.Git.GitWritePolicy, GitEnv: environment, Checkout: checkout, Writable: private, Commits: policy.commits(), NoCommit: policy.Git.NoCommit,
		LookPath: lookup, PathEntries: entries, DependencyCaches: policy.DependencyCaches,
	}
}

// recordOwnProcesses notes the processes of the worker's sandbox that run
// before a request starts: OpenCode itself and its helpers. The worker's
// commands start later.
func (s *Session) recordOwnProcesses() {
	s.processMu.Lock()
	defer s.processMu.Unlock()
	if s.processes == nil || s.ownProcesses != nil {
		return
	}
	own, err := s.processes.Processes()
	if err != nil {
		own = make(map[int]bool)
	}
	own[s.process.Process.Pid] = true
	s.ownProcesses = own
}

// HoldsWorktree keeps a writer's handle available for a final check even
// when the group stop first fails in Close, after a successful turn sweep.
func (*Session) HoldsWorktree() {}

// EndWorkerProcesses ends every process of a writing worker's sandbox that
// started during the request, also one that left OpenCode's process tree.
// OpenCode runs inside the same sandbox, so its own processes are kept: a
// session kept after a cancel goes on with them. When a cancel had to end
// OpenCode and could not confirm it, that is reported too, since OpenCode
// could still change the worktree.
func (s *Session) EndWorkerProcesses() error {
	s.processMu.Lock()
	defer s.processMu.Unlock()
	if s.processes == nil {
		return nil
	}
	// ACP can disconnect while a worktree check races with Close. Run
	// the same one-shot stop before the service drops a spent handle.
	if !s.Reusable() {
		s.endProcessGroup()
	}
	var err error
	if s.ownProcesses != nil {
		_, err = s.processes.EndProcesses(s.ownProcesses)
	}
	err = errors.Join(err, s.groupStopError())
	s.evidence.Ended(err)
	if err == nil && s.evidence.Closed() && s.processes != nil {
		// ReleaseIfEnded kept the record. Its check also covers helpers
		// spared by the turn sweep and the identity of the marker.
		return errors.New("OpenCode runtime ownership remains unconfirmed; check the attempt record and sandbox markers in the service log")
	}
	return err
}

// readOnlyShell answers a read-only worker's shell command. A read-only
// worker has no shell: a command the dependency cache rule accepts
// (sandbox.DependencyCacheCommand) runs in the read-only host sandbox and
// its result goes into the follow-up prompt; every other command is refused
// without asking.
func (s *Session) readOnlyShell(ctx context.Context, turn *turnUpdates, tool toolCall, callbackID, allow, deny string,
	answer func(string) error) error {
	call, found := turn.shellCalls[tool.ID]
	input, valid := tool.shellOperation()
	if reason := mismatchReason(valid, tool, call, found, input, allow, deny, "command"); reason != "" {
		turn.denied(tool.ID, tool.Title, denialRefused, reason)
		return answer(deny)
	}
	_, _, err := sandbox.DependencyCacheCommand(input.Command, input.directory(), *s.readOnlyScope)
	if err == nil && input.Background {
		err = errors.New(sandbox.ReasonBackground)
	}
	if err != nil {
		turn.addToolReport(fmt.Sprintf("Better Orchestrator refused the command without asking: %v\nCommand: %q", err, input.Command))
		turn.refuse(tool.ID, err.Error())
		turn.denied(tool.ID, input.Command, denialRefused, err.Error())
		return answer(deny)
	}

	call.automatic, call.held = true, true
	turn.shellCalls[tool.ID] = call
	s.runInHostSandbox(ctx, turn, hostRequest{
		toolID: tool.ID, callbackID: callbackID, input: input, operation: shellOperation(tool.ID, input),
		answer: answer, allow: allow, deny: deny, readOnly: true,
	})
	return nil
}
