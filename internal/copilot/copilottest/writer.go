package copilottest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// StepsTask starts a task that lists what the model does, one tool call after
// the other (Steps).
const StepsTask = "Do these steps: "

// Step is one tool call of a StepsTask. Exactly one of Edit, Run, Git and
// Together is set.
type Step struct {
	// Edit is the path of a file Copilot's edit tool writes Content into.
	// Copilot refuses a file outside the sandbox's writable paths itself;
	// Ask makes it ask for a permission there too (assumed, for the second
	// barrier).
	Edit    string `json:"edit,omitempty"`
	Content string `json:"content,omitempty"`
	Ask     bool   `json:"ask,omitempty"`
	// Run is a command for Copilot's shell tool. The fake runs it without a
	// sandbox, so it comes from the test alone.
	Run string `json:"run,omitempty"`
	// Sandboxed runs it in a sandbox that may write what the policy opens.
	Sandboxed bool `json:"sandboxed,omitempty"`
	// Background makes it a background command: the turn goes on, and Copilot
	// answers the prompt once the command ended. It outlives session/cancel,
	// and once it ends Copilot starts a turn of its own (measured).
	Background bool `json:"background,omitempty"`
	// Exhaust ends the turn at the credit cap, as ExhaustCreditsTask does.
	Exhaust bool `json:"exhaust,omitempty"`
	// Git is a command for the service's Git tool.
	Git string `json:"git,omitempty"`
	// Together are calls of the Git tool in one step.
	Together []Step `json:"together,omitempty"`
	// ExitWhen names a file. The process sends the call of Git, waits until
	// the file exists and exits without reading anything of the answer.
	ExitWhen string `json:"exit_when,omitempty"`
	// Directory is the directory the shell reports after Run, the checkout by
	// default.
	Directory string `json:"directory,omitempty"`
}

// Steps is the task for steps.
func Steps(steps ...Step) string {
	data, _ := json.Marshal(steps)
	return StepsTask + string(data)
}

// Scenario flags for the connection to the MCP servers the client names.
const (
	// ToolNeedsAuth reports the server as needs-auth, as Copilot does with a
	// refused token: the session opens all the same (measured).
	ToolNeedsAuth = "tool-needs-auth"
	// ImportedMCPNeedsAuth reports an authentication failure after the
	// session opens, as measured with Copilot CLI 1.0.125.
	ImportedMCPNeedsAuth = "imported-mcp-needs-auth"
	// ImportedMCPFails reports failed starts without failing the session,
	// as measured with Copilot CLI 1.0.125.
	ImportedMCPFails = "imported-mcp-fails"
	// ToolNeverConnects leaves the server pending (assumed).
	ToolNeverConnects = "tool-never-connects"
	// ToolConnectsLate reports the connection only after the answer to
	// session/new (assumed).
	ToolConnectsLate = "tool-connects-late"
	// RefusalEndsTurn ends the turn when a permission request is answered
	// with an error, as Copilot does after reject_once (assumed for a later
	// release; 1.0.125 goes on, measured). A subagent still goes on then, and
	// the notice arrives in parts (cancelNotice).
	RefusalEndsTurn = "refusal-ends-turn"
)

// mcpServer is an entry of mcpServers.
type mcpServer struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Headers []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
}

// connectServers connects to the servers of a session/new or session/load as
// measured: pending, then connected or needs-auth. The returned function
// reports what came too late for the answer.
func (s *server) connectServers(request incoming) (late func() error, err error) {
	var params struct {
		Servers []mcpServer `json:"mcpServers"`
	}
	_ = json.Unmarshal(request.Params, &params)
	if scenario(EarlyForeignGitServer) {
		if err := s.foreignGitServer(); err != nil {
			return nil, err
		}
	}
	s.servers = params.Servers
	imported, err := s.connectImportedMCPServers()
	if err != nil {
		return nil, err
	}
	afterOpen := []func() error{imported}
	for _, server := range params.Servers {
		report := func(status string) error {
			return s.event("session.mcp_server_status_changed", packet{"serverName": server.Name, "status": status, "configSource": "user"})
		}
		if err := report("pending"); err != nil {
			return nil, err
		}
		status := "connected"
		for _, method := range []string{"initialize", "notifications/initialized", "tools/list"} {
			if _, err := server.post(context.Background(), method, packet{"protocolVersion": "2025-11-25"}); err != nil {
				status = "needs-auth"
			}
		}
		switch {
		case scenario(ToolNeverConnects):
		case scenario(ToolConnectsLate):
			afterOpen = append(afterOpen, func() error { return report(status) })
		case scenario(ToolNeedsAuth):
			err = report("needs-auth")
		default:
			err = report(status)
		}
		if err != nil {
			return nil, err
		}
	}
	return func() error {
		for _, report := range afterOpen {
			if err := report(); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// postAndExit sends a tools/call, waits for the file and ends the process
// without reading from the connection.
func (m mcpServer) postAndExit(arguments packet, file string) {
	data, _ := json.Marshal(packet{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": arguments})
	request, err := http.NewRequest(http.MethodPost, m.URL, bytes.NewReader(data))
	if err != nil {
		os.Exit(6)
	}
	for _, header := range m.Headers {
		request.Header.Set(header.Name, header.Value)
	}
	connection, err := net.Dial("tcp", request.URL.Host)
	if err != nil || request.Write(connection) != nil {
		os.Exit(6)
	}
	for {
		if _, err := os.Stat(file); err == nil {
			os.Exit(5)
		}
		time.Sleep(time.Millisecond)
	}
}

// post sends one message to the server and returns its result.
func (m mcpServer) post(ctx context.Context, method string, params packet) (json.RawMessage, error) {
	body := packet{"jsonrpc": "2.0", "method": method, "params": params}
	if !strings.HasPrefix(method, "notifications/") {
		body["id"] = 1
	}
	data, _ := json.Marshal(body)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.URL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	for _, header := range m.Headers {
		request.Header.Set(header.Name, header.Value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode == http.StatusAccepted {
		return nil, err
	}
	var message struct {
		Result json.RawMessage `json:"result"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(answer, &message) != nil || message.Result == nil {
		return nil, fmt.Errorf("the MCP server answered %s: %s", response.Status, answer)
	}
	return message.Result, nil
}

// errTurnEnded stops the steps of a turn that a refusal ended.
var errTurnEnded = errors.New("the turn ended")

// errTurnCanceled stops the steps of a canceled turn.
var errTurnCanceled = errors.New("the turn was canceled")

// await waits for done and returns errTurnCanceled when session/cancel comes
// first. Everything else that arrives is set aside.
func (s *server) await(done <-chan struct{}) error {
	for i, request := range s.pending {
		if request.Method == "session/cancel" {
			s.pending = slices.Delete(s.pending, i, i+1)
			return errTurnCanceled
		}
	}
	for {
		select {
		case <-done:
			return nil
		case request, ok := <-s.inbox:
			if !ok {
				return s.readErr
			}
			if request.Method == "session/cancel" {
				return errTurnCanceled
			}
			s.pending = append(s.pending, request)
		}
	}
}

// runSteps does the steps of a StepsTask and ends the turn, or answers the
// cancel that arrives meanwhile.
func (s *server) runSteps(id json.RawMessage, list string) error {
	err := s.takeSteps(id, list)
	if errors.Is(err, errTurnCanceled) {
		return s.cancelTurn([]json.RawMessage{id})
	}
	return err
}

func (s *server) takeSteps(id json.RawMessage, list string) error {
	var steps []Step
	if err := json.Unmarshal([]byte(list), &steps); err != nil {
		return err
	}
	// A tool call ID is never used again in a session.
	s.stepTurns++
	prefix := ""
	if s.stepTurns > 1 {
		prefix = fmt.Sprintf("turn-%d-", s.stepTurns)
	}
	for i, step := range steps {
		if step.Exhaust {
			return s.exhaustCredits(id)
		}
		err := s.runStep(fmt.Sprintf("%sstep-%d", prefix, i+1), step)
		if errors.Is(err, errTurnEnded) {
			if err := s.cancelNotice(); err != nil {
				return err
			}
			return s.finish(id, "end_turn")
		}
		if err != nil {
			return err
		}
		// The model sees the result and goes on.
		if err := s.modelFinished(""); err != nil {
			return err
		}
		if err := s.event("model.call_start", packet{"model": s.config["model"]}); err != nil {
			return err
		}
	}
	if err := s.say("Done."); err != nil {
		return err
	}
	for len(s.background) != 0 {
		if err := s.await(s.background[0]); err != nil {
			return err
		}
		s.background = s.background[1:]
	}
	return s.finish(id, "end_turn")
}

// cancelNotice is what a turn shows that a refusal ended: a subagent's model
// and its reply (the shape of both is measured), and the notice in parts
// (assumed).
func (s *server) cancelNotice() error {
	if err := s.send(packet{"method": "github.com/copilot/sessionEvent", "params": packet{
		"sessionId": s.sessionID, "agentId": "subagent", "type": "model.call_start", "data": packet{"model": s.config["model"], "parentToolCallId": "task"},
	}}); err != nil {
		return err
	}
	for _, message := range [][]string{{"OK", ""}, {"Info: ", "Operation cancelled by user"}} {
		if err := s.say(message...); err != nil {
			return err
		}
	}
	return s.modelFinished("subagent")
}

func (s *server) runStep(id string, step Step) error {
	switch {
	case step.Edit != "":
		return s.edit(id, step)
	case step.Run != "":
		return s.shell(id, step)
	case step.Git != "":
		return s.callGitTool(map[string]Step{id: step})
	default:
		calls := map[string]Step{}
		for i, call := range step.Together {
			calls[fmt.Sprintf("%s-%d", id, i+1)] = call
		}
		return s.callGitTool(calls)
	}
}

// edit writes a file with Copilot's edit tool (measured shapes).
func (s *server) edit(id string, step Step) error {
	title := "Create file"
	if _, err := os.Lstat(step.Edit); err == nil {
		title = "Edit file"
	}
	locations := []packet{{"path": step.Edit}}
	if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": id, "title": "Creating " + step.Edit, "kind": "edit", "status": "pending",
		"rawInput": packet{"path": step.Edit, "file_text": step.Content}, "locations": locations}); err != nil {
		return err
	}
	if !step.Ask && !s.writable(step.Edit) {
		return s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "failed",
			"rawOutput": packet{"message": "Outside the sandbox's writable paths.", "code": "failure"}})
	}
	diff := "\ndiff --git a" + step.Edit + " b" + step.Edit + "\nindex 0000000..0000000\n--- a/dev/null\n+++ b" + step.Edit + "\n@@ -1,0 +1,1 @@\n+" + step.Content + "\n"
	allowed, err := s.requestPermission(packet{"toolCallId": id, "title": title, "kind": "edit", "status": "pending",
		"rawInput": packet{"fileName": step.Edit, "diff": diff}, "locations": locations})
	if err != nil || !allowed {
		return errors.Join(err, s.deniedCall(id, unansweredPermission))
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(step.Edit), 0o755), os.WriteFile(step.Edit, []byte(step.Content), 0o644)); err != nil {
		return err
	}
	return s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "content": textContent("File created")})
}

// writable reports whether the policy opens path for writing.
func (s *server) writable(path string) bool {
	resolved, rest := path, ""
	for {
		physical, err := filepath.EvalSymlinks(resolved)
		if err == nil {
			path = filepath.Join(physical, rest)
			break
		}
		if resolved == filepath.Dir(resolved) {
			return false
		}
		rest = filepath.Join(filepath.Base(resolved), rest)
		resolved = filepath.Dir(resolved)
	}
	in := func(directories []string) bool {
		return slices.ContainsFunc(directories, func(directory string) bool { return path == directory || strings.HasPrefix(path, directory+"/") })
	}
	files := s.sandbox.Sandbox.UserPolicy.Filesystem
	return in(files.ReadwritePaths) && !in(files.ReadonlyPaths) && !in(files.DeniedPaths)
}

// shell runs a command with Copilot's shell tool. A rule of --deny-tool
// refuses it without a permission request (measured).
func (s *server) shell(id string, step Step) error {
	command, directory := step.Run, step.Directory
	if directory == "" {
		directory = s.directory
	}
	if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": id, "title": command, "kind": "execute", "status": "pending",
		"rawInput": packet{"command": command, "description": "Run it"}}); err != nil {
		return err
	}
	if rule := deniedBy(command); rule != "" {
		return s.failedCall(id, "Permission to run this tool was denied due to the following rules: `"+rule+"`")
	}
	allowed, err := s.requestPermission(packet{"toolCallId": id, "title": command, "kind": "execute", "status": "pending",
		"rawInput": packet{"command": command, "commands": []string{strings.Fields(command)[0]}}})
	if err != nil || !allowed {
		return errors.Join(err, s.deniedCall(id, unansweredPermission))
	}
	process := exec.Command("/bin/sh", "-c", command)
	if step.Sandboxed {
		process = exec.Command("/usr/bin/sandbox-exec", "-p", s.writeProfile(), "/bin/sh", "-c", command)
	}
	process.Dir = s.directory
	// A group of its own, as Copilot gives every command (measured).
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var output bytes.Buffer
	ended := make(chan struct{})
	if step.Background {
		if err := process.Start(); err != nil {
			return err
		}
		s.background = append(s.background, ended)
		go func() {
			_ = process.Wait()
			close(ended)
			s.backgroundEnds <- struct{}{}
		}()
		return s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed",
			"content": textContent("<command started in background with shellId: 1>")})
	}
	process.Stdout, process.Stderr = &output, &output
	// What a command leaves running must not hold the fake up.
	process.WaitDelay = 100 * time.Millisecond
	if err := process.Start(); err != nil {
		return err
	}
	go func() { _ = process.Wait(); close(ended) }()
	if err := s.await(ended); err != nil {
		_ = syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
		<-ended
		return err
	}
	code := process.ProcessState.ExitCode()
	if code < 0 {
		fmt.Fprintln(&output, process.ProcessState.String())
	}
	text := fmt.Sprintf("%s\n<shellId: 1 completed with exit code %d>", output.Bytes(), code)
	return s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "content": textContent(text),
		"rawOutput": packet{"content": text, "contents": []packet{{"type": "shell_exit", "shellId": "1", "exitCode": code, "cwd": directory}}}})
}

// writeProfile is a sandbox that writes what the policy opens, as Copilot's.
func (s *server) writeProfile() string {
	files := s.sandbox.Sandbox.UserPolicy.Filesystem
	rules := func(paths []string) string {
		rules := ""
		for _, path := range paths {
			rules += fmt.Sprintf(" (subpath %q)", path)
		}
		return rules
	}
	profile := `(version 1)(allow default)`
	if scenario(ReadMarkers) {
		// Exercise the generated grants with real Seatbelt file reads.
		// Keep this independent of the fake's ACP permission requests.
		system := []string{"/sbin", "/usr", "/Library", "/private/etc", "/private/var/db/timezone", "/private/var/db/dyld", "/private/var/select", "/dev/fd"}
		profile += `(deny network*)(deny file-read-data file-read-xattr)
			(allow file-read-data file-read-xattr (literal "/dev/null") (literal "/dev/urandom")
			(literal "/") (literal "/opt") (literal "/dev/zero") (literal "/dev/tty")
			(literal "/dev/dtracehelper") (literal "/dev/autofs_nowait")
			(literal "/dev/random") (literal "/private/var/db/xcode_select_link")` +
			rules(slices.Concat(systemReads, system, files.ReadwritePaths, files.ReadonlyPaths)) + ")"
	}
	return profile + `(deny file-write*)(allow file-write* (literal "/dev/null")` + rules(files.ReadwritePaths) + ")" +
		"(deny file-read*" + rules(files.DeniedPaths) + ` (literal "/nowhere"))` +
		"(deny file-write*" + rules(slices.Concat(files.ReadonlyPaths, files.DeniedPaths)) + ` (literal "/nowhere"))`
}

// OwnTurnText is what the model says in ownTurn.
const OwnTurnText = "The background command ended."

// ownTurn is the turn Copilot starts by itself after a background command
// that outlived its request ended: no session/prompt asked for it (measured).
func (s *server) ownTurn() error {
	s.background = nil
	appendLog(packet{"own_turn": true})
	for _, step := range []func() error{
		func() error {
			return s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "own-turn", "title": "Reading shell output", "kind": "read", "status": "pending"})
		},
		func() error { return s.event("model.call_start", packet{"model": s.config["model"]}) },
		func() error {
			if scenario(OwnTurnGoesOn) {
				time.Sleep(OwnTurnDelay)
				appendLog(packet{"own_command": true})
			}
			return nil
		},
		func() error { return s.modelFinished("") },
		func() error { return s.event("session.usage_checkpoint", s.nextCheckpoint()) },
		func() error { return s.say(OwnTurnText) },
		func() error { return s.event("assistant.idle", packet{}) },
		func() error { return s.event("session.idle", packet{"mode": "interactive"}) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// deniedBy is the --deny-tool rule that names a Git command of a line, or "".
func deniedBy(command string) string {
	for _, argument := range os.Args {
		rule, found := strings.CutPrefix(argument, "--deny-tool=")
		if !found {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(rule, "shell("), ")")
		if strings.Contains(" "+command+" ", " "+name+" ") {
			return rule
		}
	}
	return ""
}

// unansweredPermission is what the model reads after a JSON-RPC error
// (measured).
const unansweredPermission = "Permission denied because no permission response path was available. Configure an interactive permission response path, or try an alternative that does not require this permission."

// deniedCall ends a call the client refused.
func (s *server) deniedCall(id, message string) error {
	if err := s.failedCall(id, message); err != nil {
		return err
	}
	if scenario(RefusalEndsTurn) {
		return errTurnEnded
	}
	return nil
}

func (s *server) failedCall(id, message string) error {
	return s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "failed", "rawOutput": packet{"message": message, "code": "denied"}})
}

// callGitTool calls the first MCP server's worktree_git, all calls at once.
// The server is allowed by --allow-tool, so no permission is asked (measured).
func (s *server) callGitTool(calls map[string]Step) error {
	const title = "better_orchestrator-worktree_git"
	for id, call := range calls {
		if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": id, "title": title, "kind": "other", "status": "pending",
			"rawInput": packet{"command": call.Git}}); err != nil {
			return err
		}
	}
	if len(s.servers) == 0 {
		return errors.New("the client named no MCP server")
	}
	results := map[string]json.RawMessage{}
	var mu sync.Mutex
	var all sync.WaitGroup
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var failure error
	for id, call := range calls {
		all.Go(func() {
			arguments := packet{"name": "worktree_git", "arguments": packet{"command": call.Git},
				"_meta": packet{"com.github.copilot/toolCallId": id, "com.github.copilot/turnId": "turn"}}
			if call.ExitWhen != "" {
				s.servers[0].postAndExit(arguments, call.ExitWhen)
			}
			result, err := s.servers[0].post(ctx, "tools/call", arguments)
			mu.Lock()
			defer mu.Unlock()
			results[id], failure = result, errors.Join(failure, err)
		})
	}
	answered := make(chan struct{})
	go func() { all.Wait(); close(answered) }()
	if err := s.await(answered); err != nil {
		// Copilot waits no longer for the server.
		stop()
		return err
	}
	if failure != nil {
		return failure
	}
	for id, raw := range results {
		appendLog(packet{"git": calls[id].Git, "id": id, "tool_result": raw})
		var result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(raw, &result); err != nil || len(result.Content) != 1 {
			return fmt.Errorf("tool result %s: %w", raw, err)
		}
		update := packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "content": textContent(result.Content[0].Text)}
		if result.IsError {
			update = packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "failed",
				"rawOutput": packet{"message": "MCP server 'better_orchestrator': " + result.Content[0].Text, "code": "failure"}}
		}
		if err := s.update(update); err != nil {
			return err
		}
	}
	return nil
}

func textContent(text string) []packet {
	return []packet{{"type": "content", "content": packet{"type": "text", "text": text}}}
}

// say writes one message in the given chunks, which share its ID (measured).
func (s *server) say(chunks ...string) error {
	s.messages++
	id := fmt.Sprintf("message-%d", s.messages)
	for _, text := range chunks {
		if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": packet{"type": "text", "text": text}}); err != nil {
			return err
		}
	}
	return nil
}
