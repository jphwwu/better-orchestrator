package copilottest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	// Git is a command for the service's Git tool.
	Git string `json:"git,omitempty"`
	// Together are calls of the Git tool in one step.
	Together []Step `json:"together,omitempty"`
	// Exit ends the process before it reads the result of Git.
	Exit bool `json:"exit,omitempty"`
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
	// ToolNeverConnects leaves the server pending (assumed).
	ToolNeverConnects = "tool-never-connects"
	// ToolConnectsLate reports the connection only after the answer to
	// session/new (assumed).
	ToolConnectsLate = "tool-connects-late"
	// RefusalEndsTurn ends the turn when a permission request is answered
	// with an error, as Copilot does after reject_once (assumed for a later
	// release; 1.0.125 goes on, measured).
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
	s.servers = params.Servers
	late = func() error { return nil }
	for _, server := range params.Servers {
		report := func(status string) error {
			return s.event("session.mcp_server_status_changed", packet{"serverName": server.Name, "status": status, "configSource": "user"})
		}
		if err := report("pending"); err != nil {
			return nil, err
		}
		status := "connected"
		for _, method := range []string{"initialize", "notifications/initialized", "tools/list"} {
			if _, err := server.post(method, packet{"protocolVersion": "2025-11-25"}); err != nil {
				status = "needs-auth"
			}
		}
		switch {
		case scenario(ToolNeverConnects):
		case scenario(ToolConnectsLate):
			late = func() error { return report(status) }
		case scenario(ToolNeedsAuth):
			err = report("needs-auth")
		default:
			err = report(status)
		}
		if err != nil {
			return nil, err
		}
	}
	return late, nil
}

// post sends one message to the server and returns its result.
func (m mcpServer) post(method string, params packet) (json.RawMessage, error) {
	body := packet{"jsonrpc": "2.0", "method": method, "params": params}
	if !strings.HasPrefix(method, "notifications/") {
		body["id"] = 1
	}
	data, _ := json.Marshal(body)
	request, err := http.NewRequest(http.MethodPost, m.URL, bytes.NewReader(data))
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

// runSteps does the steps of a StepsTask and ends the turn.
func (s *server) runSteps(id json.RawMessage, list string) error {
	var steps []Step
	if err := json.Unmarshal([]byte(list), &steps); err != nil {
		return err
	}
	for i, step := range steps {
		err := s.runStep(fmt.Sprintf("step-%d", i+1), step)
		if errors.Is(err, errTurnEnded) {
			if err := s.say("Info: Operation cancelled by user"); err != nil {
				return err
			}
			return s.finish(id, "end_turn")
		}
		if err != nil {
			return err
		}
		// The model sees the result and goes on.
		if err := s.event("model.call_start", packet{"model": s.config["model"]}); err != nil {
			return err
		}
	}
	if err := s.say("Done."); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}

func (s *server) runStep(id string, step Step) error {
	switch {
	case step.Edit != "":
		return s.edit(id, step)
	case step.Run != "":
		return s.shell(id, step.Run)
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
func (s *server) shell(id, command string) error {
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
	process.Dir = s.directory
	output, _ := process.CombinedOutput()
	code := process.ProcessState.ExitCode()
	text := fmt.Sprintf("%s\n<shellId: 1 completed with exit code %d>", output, code)
	return s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "content": textContent(text),
		"rawOutput": packet{"content": text, "contents": []packet{{"type": "shell_exit", "shellId": "1", "exitCode": code, "cwd": s.directory}}}})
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
	var failure error
	for id, call := range calls {
		all.Go(func() {
			result, err := s.servers[0].post("tools/call", packet{"name": "worktree_git", "arguments": packet{"command": call.Git},
				"_meta": packet{"com.github.copilot/toolCallId": id, "com.github.copilot/turnId": "turn"}})
			if call.Exit {
				os.Exit(5)
			}
			mu.Lock()
			defer mu.Unlock()
			results[id], failure = result, errors.Join(failure, err)
		})
	}
	all.Wait()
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

func (s *server) say(text string) error {
	return s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": text}})
}
