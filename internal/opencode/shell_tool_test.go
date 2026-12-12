//go:build darwin

package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// shellToolReply is what OpenCode receives for a call of the shell tool.
type shellToolReply struct {
	status int
	result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	err *rpcError
}

func (r shellToolReply) text() string {
	var parts []string
	for _, block := range r.result.Content {
		parts = append(parts, block.Text)
	}
	return strings.Join(parts, "\n")
}

// withShellTool offers the fixture's session the shell tool, the way a
// session opened on an OpenCode that can call it does.
func (f *acpFixture) withShellTool(t *testing.T) *shellTool {
	t.Helper()
	tool, err := startShellTool()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tool.Close)
	tool.setSession(f.session.sessionID)
	f.session.shellTool = tool
	return tool
}

// postShellTool sends one JSON-RPC message to the shell tool as OpenCode's
// MCP client does, with the given token.
func postShellTool(ctx context.Context, tool *shellTool, token string, body any) (shellToolReply, error) {
	data, _ := json.Marshal(body)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tool.url, bytes.NewReader(data))
	if err != nil {
		return shellToolReply{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return shellToolReply{}, err
	}
	defer response.Body.Close()

	reply := shellToolReply{status: response.StatusCode}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if json.NewDecoder(response.Body).Decode(&envelope) == nil {
		reply.err = envelope.Error
		_ = json.Unmarshal(envelope.Result, &reply.result)
	}
	return reply, nil
}

func shellToolCallMessage(sessionID string, input map[string]any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{
		"name": "shell", "arguments": input, "_meta": map[string]any{"ai.opencode/sessionID": sessionID},
	}}
}

// callShellTool calls the shell tool and plays the event loop's part until
// OpenCode has the answer.
func (f *acpFixture) callShellTool(t *testing.T, input map[string]any) shellToolReply {
	t.Helper()
	tool := f.session.shellTool
	answered := make(chan shellToolReply, 1)
	go func() {
		reply, err := postShellTool(t.Context(), tool, tool.token, shellToolCallMessage(f.session.sessionID, input))
		if err != nil {
			t.Error(err)
		}
		answered <- reply
	}()
	for {
		select {
		case call := <-tool.calls:
			f.session.runShellTool(t.Context(), f.turn, call)
		case reply := <-answered:
			return reply
		case <-time.After(time.Minute):
			t.Fatal("the shell tool did not answer")
		}
	}
}

// A command Better Orchestrator runs in the host sandbox comes back as the
// tool's own result with its real exit code, a failing one too: nothing is
// declined and nothing waits for a follow-up prompt.
func startShellTool() (*shellTool, error) { return startWorkerTool(true, nil) }

func TestShellToolReturnsAHostSandboxRunAsTheToolsResult(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	f.withShellTool(t)

	for command, want := range map[string]string{
		"echo built":                "exit code 0.",
		"kustomize-missing-command": "exit code 127.",
	} {
		reply := f.callShellTool(t, map[string]any{"command": command, "description": "Check"})
		if reply.err != nil || reply.result.IsError || !strings.Contains(reply.text(), want) {
			t.Fatalf("%s: reply = %+v %q", command, reply.err, reply.text())
		}
	}
	if !strings.HasPrefix(f.callShellTool(t, map[string]any{"command": "echo built"}).text(), "built\n") {
		t.Fatal("the output is missing from the result")
	}
	if reports := f.turn.takeToolReports(); len(reports) != 0 || len(f.operations) != 0 {
		t.Fatalf("reports %q and approvals %+v, want neither", reports, f.operations)
	}
}

// OpenCode receives the shell tool with the new session when its handshake
// offers HTTP MCP servers; without, the tool closes and the worker's first
// request says that results come back in a follow-up message.
func TestSessionOffersTheShellToolOnlyToAnOpenCodeThatCallsIt(t *testing.T) {
	for name, http := range map[string]bool{"offers http": true, "no http": false} {
		t.Run(name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "requests.log")
			capabilities := `{}`
			if http {
				capabilities = `{"mcpCapabilities":{"http":true,"sse":false}}`
			}
			script := `
while IFS= read -r line; do
	printf '%s\n' "$line" >> '` + log + `'
	id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
	case "$line" in
	*'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":` + capabilities + `}}\n' "$id" ;;
	*'"method":"session/new"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_tool"}}\n' "$id" ;;
	*) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"unexpected"}}\n' "$id" ;;
	esac
done
`
			session, _ := checkedSession(t, t.Context(), script)
			defer session.Close()
			tool, err := startShellTool()
			if err != nil {
				t.Fatal(err)
			}
			session.shellTool = tool

			if err := session.initialize(t.Context(), WorkerPolicy{Checkout: t.TempDir(), DependencyCaches: []string{"/cache"}}, "", "", "", nil); err != nil {
				t.Fatal(err)
			}
			requests, _ := os.ReadFile(log)
			offered := strings.Contains(string(requests), `"mcpServers":[{"headers":[{"name":"Authorization","value":"Bearer `+tool.token+`"}],"name":"`+shellToolServer+`","type":"http","url":"`+tool.url+`"}]`)
			if offered != http || (session.shellTool != nil) != http || (tool.session() == "ses_tool") != http {
				t.Fatalf("offered=%v kept=%v session=%q\n%s", offered, session.shellTool != nil, tool.session(), requests)
			}
			if !http && !strings.Contains(session.shellToolNote, "follow-up message") {
				t.Fatalf("note = %q", session.shellToolNote)
			}
		})
	}
}

// A worker with a shell may use the shell tool's MCP server, and only it,
// without asking; a read-only worker without dependency caches gets none.
func TestConfigurationAllowsOnlyTheShellToolsServer(t *testing.T) {
	policyEffect := func(config map[string]json.RawMessage, server string) string {
		var policies []restriction
		if err := json.Unmarshal(config["policies"], &policies); err != nil {
			t.Fatal(err)
		}
		effect := "allow"
		for _, policy := range policies {
			if policy.Action == "mcp.use" && (policy.Resource == "*" || policy.Resource == server) {
				effect = policy.Effect // OpenCode applies the last matching rule.
			}
		}
		return effect
	}
	for name, test := range map[string]struct {
		policy WorkerPolicy
		offers bool
	}{
		"writer":           {WorkerPolicy{Checkout: "/repo", SourceCheckout: "/source"}, true},
		"read-only caches": {WorkerPolicy{Checkout: "/repo", DependencyCaches: []string{"/home/.m2/repository"}}, true},
		"read-only":        {WorkerPolicy{Checkout: "/repo"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			config := applyWorkerConfig(test.policy, map[string]json.RawMessage{})
			var permissions []restriction
			if err := json.Unmarshal(config["permissions"], &permissions); err != nil {
				t.Fatal(err)
			}
			want := map[bool]string{true: "allow", false: "deny"}[test.offers]
			if effect := openCodeEffect(permissions, shellToolName, "*"); effect != want {
				t.Errorf("%s = %s, want %s", shellToolName, effect, want)
			}
			if effect := policyEffect(config, shellToolServer); effect != want {
				t.Errorf("mcp.use %s = %s, want %s", shellToolServer, effect, want)
			}
			if effect := policyEffect(config, "other"); effect != "deny" {
				t.Errorf("mcp.use of another server = %s", effect)
			}
		})
	}
}

// The Git broker's result, also a failed broker run, is the tool's result;
// a Git write the broker declines and a commit of a worker with commit:
// never stay refusals, with their reason, and nothing waits for a
// follow-up prompt.
func TestShellToolRoutesGitThroughTheBroker(t *testing.T) {
	for _, test := range []struct {
		name, command string
		scope         func(t *testing.T, f *acpFixture) *sandbox.Scope
		want          string
		isError       bool
	}{
		{"broker", "git add .", func(_ *testing.T, f *acpFixture) *sandbox.Scope {
			// The fixture has no verified worktree, so the broker stops
			// without a Git exit code.
			return &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath, Commits: true}
		}, "git add .", false},
		{"declined write", "git switch other && git commit -m change", func(_ *testing.T, f *acpFixture) *sandbox.Scope {
			return &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath, Commits: true}
		}, sandbox.DeclinedGit("git switch other && git commit -m change"), true},
		{"commit never", "git commit -m change", func(t *testing.T, f *acpFixture) *sandbox.Scope {
			policy := WorkerPolicy{Checkout: f.checkout, SourceCheckout: f.checkout, Git: sandbox.GitMetadata{NoCommit: true}}
			return shellScope(policy, os.Environ(), t.TempDir())
		}, sandbox.CommitRefusal(), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newACPFixture(t)
			f.withShellTool(t)
			f.session.shellScope = test.scope(t, f)

			reply := f.callShellTool(t, map[string]any{"command": test.command})
			if reply.err != nil || reply.result.IsError != test.isError || !strings.Contains(reply.text(), test.want) {
				t.Fatalf("reply = %+v %q", reply.err, reply.text())
			}
			if reports := f.turn.takeToolReports(); len(reports) != 0 || len(f.operations) != 0 {
				t.Fatalf("reports %q and approvals %+v, want neither", reports, f.operations)
			}
		})
	}
}

// A command that needs the user's approval does not run; the result sends
// the model to OpenCode's own shell tool, whose permission request asks.
// With approvals disabled it is declined the way OpenCode's shell would be.
func TestShellToolSendsACommandThatNeedsAnApprovalToOpenCodesShell(t *testing.T) {
	for _, test := range []struct {
		name      string
		approvals bool
		want      string
	}{
		{"approvals", true, "OpenCode's own shell tool"},
		{"no approvals", false, runtime.ApprovalsDisabled},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newACPFixture(t)
			f.withHostSandbox(t)
			f.withShellTool(t)
			if !test.approvals {
				f.turn.approvals = nil
			}
			marker := filepath.Join(f.checkout, "ran")

			reply := f.callShellTool(t, map[string]any{"command": "curl https://example.invalid; touch " + marker})
			if reply.err != nil || !reply.result.IsError || !strings.Contains(reply.text(), test.want) {
				t.Fatalf("reply = %+v %q", reply.err, reply.text())
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the command ran: %v", err)
			}
			if len(f.operations) != 0 || len(f.turn.takeToolReports()) != 0 {
				t.Fatalf("approvals %+v", f.operations)
			}
		})
	}
}

// The request history shows a call of the shell tool as the command it
// ran, with the result and exit code of the run; a refused Git write shows
// its reason.
func TestShellToolCallsShowAsTheirCommands(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	f.withShellTool(t)
	var updates []runtime.ToolUpdate
	f.turn.tool = func(update runtime.ToolUpdate) { updates = append(updates, update) }
	show := func(id, status, command string) {
		update := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "title": shellToolName, "kind": "other",
			"status": status, "rawInput": map[string]any{"command": command, "description": "Check"}}
		if status == "completed" {
			update["content"] = []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "OpenCode's copy"}}}
		}
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "session-1", "update": update}})
		f.handle(t, string(data))
	}

	const command = "echo out; exit 3"
	show("call-1", "in_progress", command)
	f.callShellTool(t, map[string]any{"command": command, "description": "Check"})
	show("call-1", "completed", command)
	last := updates[len(updates)-1]
	if last.Kind != "exec" || last.Call != command || last.Directory != f.checkout || last.Status != "failed" ||
		last.ExitCode == nil || *last.ExitCode != 3 || last.Output == nil || !strings.HasPrefix(*last.Output, "out\n") {
		t.Fatalf("shown update = %+v", last)
	}

	f.session.shellScope.Commits = true
	const write = "git switch other && git commit -m change"
	show("call-2", "in_progress", write)
	f.callShellTool(t, map[string]any{"command": write, "description": "Check"})
	show("call-2", "failed", write)
	refused := false
	for _, update := range updates {
		refused = refused || update.ItemID == "call-2" && update.Refusal == sandbox.GitWriteDeclinedReason
	}
	if !refused {
		t.Fatalf("the refusal is missing: %+v", updates)
	}
}

// A run Seatbelt denied something in keeps its result, which says how to
// run the command with the network: OpenCode's own shell tool. Its
// permission request then opens the host sandbox denial at once, from the
// first run, without running the command in the host sandbox again.
func TestShellToolHostSandboxDenialLeadsToOpenCodesShell(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	f.withShellTool(t)
	outside := filepath.Join(sandboxtest.HostTempDir(t), "outside.txt")
	if err := os.WriteFile(outside, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	command := "echo run >> runs.log; /bin/cat " + outside

	reply := f.callShellTool(t, map[string]any{"command": command})
	if reply.result.IsError || !strings.Contains(reply.text(), "Seatbelt denied") || !strings.Contains(reply.text(), "OpenCode's own shell tool") {
		t.Fatalf("reply = %q", reply.text())
	}
	if len(f.operations) != 0 {
		t.Fatalf("the tool's call opened an approval: %+v", f.operations)
	}

	f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
	if len(f.operations) != 1 || f.operations[0].Kind != runtime.HostSandboxDenialKind ||
		!strings.Contains(strings.Join(f.operations[0].Denials, "\n"), outside) {
		t.Fatalf("operations = %+v", f.operations)
	}
	f.finishHostRuns(t)
	if runs, _ := os.ReadFile(filepath.Join(f.checkout, "runs.log")); string(runs) != "run\n" {
		t.Fatalf("the host sandbox ran the command %q", runs)
	}
}

// deniedToolRun lets the shell tool run a command that Seatbelt denies a
// read outside the worktree; each run appends a line to runs.log.
func deniedToolRun(t *testing.T, f *acpFixture) string {
	t.Helper()
	outside := filepath.Join(sandboxtest.HostTempDir(t), "outside.txt")
	if err := os.WriteFile(outside, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	command := "echo run >> runs.log; /bin/cat " + outside
	if reply := f.callShellTool(t, map[string]any{"command": command}); !strings.Contains(reply.text(), "Seatbelt denied") {
		t.Fatalf("reply = %q", reply.text())
	}
	return command
}

func toolRuns(t *testing.T, f *acpFixture) string {
	t.Helper()
	runs, _ := os.ReadFile(filepath.Join(f.checkout, "runs.log"))
	return string(runs)
}

// Declining the host sandbox denial that opened from the shell tool's run
// gives the model no second copy of that result: a single line says the
// earlier result stands.
func TestDecliningAReusedDenialDoesNotDeliverTheResultAgain(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	f.withShellTool(t)
	var decide func(runtime.Decision) error
	f.turn.approvals.Pending = func(_ string, operation runtime.Operation, decision func(runtime.Decision) error) {
		f.operations, decide = append(f.operations, operation), decision
	}
	command := deniedToolRun(t, f)

	f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
	if len(f.operations) != 1 || decide == nil {
		t.Fatalf("operations = %+v", f.operations)
	}
	if err := decide(runtime.Deny); err != nil {
		t.Fatal(err)
	}
	reports := f.turn.takeToolReports()
	if len(reports) != 1 || !strings.Contains(reports[0], "earlier result") || strings.Contains(reports[0], "Seatbelt denied") {
		t.Fatalf("reports = %q", reports)
	}
	if !strings.Contains(f.reply(t), `"optionId":"reject"`) {
		t.Fatal("OpenCode's own run was not declined")
	}
}

// The stored run serves only the next native permission request, and only
// if no other call of the shell tool came between: otherwise the command
// runs in the host sandbox again.
func TestAReusedDenialServesOnlyTheNextRequest(t *testing.T) {
	for name, between := range map[string]func(f *acpFixture){
		"another tool call": func(f *acpFixture) {
			f.callShellTool(t, map[string]any{"command": "true"})
		},
		"another native request": func(f *acpFixture) {
			f.ask(t, 3, "execute", "shell", "true", shellInputFor(f, "true"))
			f.finishHostRuns(t)
			// The fixture's calls share one ID; the next request is a new call.
			delete(f.turn.shellCalls, "call-1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newACPFixture(t)
			f.withHostSandbox(t)
			f.withShellTool(t)
			command := deniedToolRun(t, f)
			between(f)

			f.ask(t, 4, "execute", "shell", command, shellInputFor(f, command))
			f.finishHostRuns(t)
			if runs := toolRuns(t, f); runs != "run\nrun\n" {
				t.Fatalf("runs = %q, want a second run", runs)
			}
		})
	}
}

// A call that ended before the event loop took it runs nothing.
func TestShellToolRunsNothingForACallThatAlreadyEnded(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	f.withShellTool(t)
	marker := filepath.Join(f.checkout, "ran")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	answered := make(chan shellToolResult, 1)
	call := shellToolCall{ctx: ended, input: shellInput{Command: "touch " + marker}, answer: func(result shellToolResult) { answered <- result }}

	f.session.runShellTool(t.Context(), f.turn, call)
	f.turn.hostRuns.Wait()
	if result := <-answered; !result.isError {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the command ran: %v", err)
	}
}

// Without host sandbox directories nothing runs through the tool, a read
// included.
func TestShellToolRefusesReadsWithoutTheHostSandbox(t *testing.T) {
	f := newACPFixture(t)
	f.withShellTool(t)
	f.session.shellScope = &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath}
	reply := f.callShellTool(t, map[string]any{"command": "ls"})
	if !reply.result.IsError || strings.Contains(reply.text(), "ran this command") {
		t.Fatalf("reply = %q", reply.text())
	}
}

// OpenCode stopping to wait for a call (the call was interrupted, or
// OpenCode exited) stops its command, and the session ending ends every
// call: nothing keeps running and nothing hangs.
func TestShellToolStopsTheCommandWhenOpenCodeStopsWaiting(t *testing.T) {
	for _, ending := range []string{"call ends", "session ends"} {
		t.Run(ending, func(t *testing.T) {
			f := newACPFixture(t)
			f.withHostSandbox(t)
			tool := f.withShellTool(t)
			marker := filepath.Join(f.checkout, "finished")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			answered := make(chan error, 1)
			go func() {
				_, err := postShellTool(ctx, tool, tool.token,
					shellToolCallMessage(f.session.sessionID, map[string]any{"command": "sleep 2; touch " + marker}))
				answered <- err
			}()
			f.session.runShellTool(t.Context(), f.turn, <-tool.calls)
			time.Sleep(300 * time.Millisecond)
			if ending == "call ends" {
				cancel()
			} else {
				tool.Close()
			}

			stopped := make(chan struct{})
			go func() {
				f.turn.hostRuns.Wait()
				close(stopped)
			}()
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("the command kept running")
			}
			select {
			case <-answered:
			case <-time.After(5 * time.Second):
				t.Fatal("the call hangs")
			}
			time.Sleep(2500 * time.Millisecond)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the command finished: %v", err)
			}
		})
	}
}

// Only this worker's OpenCode reaches the tool: a request without the
// token, with another token, from a web page or for another session runs
// nothing.
func TestShellToolAnswersOnlyItsOwnSession(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	tool := f.withShellTool(t)
	marker := filepath.Join(f.checkout, "ran")
	call := shellToolCallMessage(f.session.sessionID, map[string]any{"command": "touch " + marker})

	for name, token := range map[string]string{"no token": "", "other token": "other"} {
		if reply, err := postShellTool(t.Context(), tool, token, call); err != nil || reply.status != http.StatusUnauthorized {
			t.Errorf("%s: HTTP %d, %v", name, reply.status, err)
		}
	}
	data, _ := json.Marshal(call)
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, tool.url, bytes.NewReader(data))
	request.Header.Set("Authorization", "Bearer "+tool.token)
	request.Header.Set("Origin", "https://example.com")
	if response, err := http.DefaultClient.Do(request); err != nil || response.StatusCode != http.StatusForbidden {
		t.Errorf("a web page's request: %v %v", response, err)
	} else {
		_ = response.Body.Close()
	}
	reply, err := postShellTool(t.Context(), tool, tool.token, shellToolCallMessage("other-session", map[string]any{"command": "touch " + marker}))
	if err != nil || reply.err == nil {
		t.Errorf("another session's call: %+v, %v", reply, err)
	}

	select {
	case call := <-tool.calls:
		t.Fatalf("a refused request reached the session: %+v", call.input)
	default:
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the command ran: %v", err)
	}
}

// A directory outside the worktree, a read-only worker's command outside
// the dependency caches and a worker without a shell are refused; a
// read-only worker's dependency cache command runs.
func TestShellToolRefusesWhatOpenCodesShellWouldNotRun(t *testing.T) {
	f := newACPFixture(t)
	f.withHostSandbox(t)
	f.withShellTool(t)
	reply := f.callShellTool(t, map[string]any{"command": "pwd", "workdir": sandboxtest.HostTempDir(t)})
	if !reply.result.IsError || !strings.Contains(reply.text(), "worktree") {
		t.Fatalf("outside the worktree: %q", reply.text())
	}

	readOnly, caches := readOnlyCacheFixture(t)
	readOnly.withShellTool(t)
	if reply := readOnly.callShellTool(t, map[string]any{"command": "unzip -l " + caches.Jar}); reply.result.IsError ||
		!strings.Contains(reply.text(), "com/example/Fixture.class") {
		t.Fatalf("cache command: %q", reply.text())
	}
	if reply := readOnly.callShellTool(t, map[string]any{"command": "ls"}); !reply.result.IsError ||
		!strings.Contains(reply.text(), "refused") {
		t.Fatalf("other read-only command: %q", reply.text())
	}

	none := newACPFixture(t)
	none.withShellTool(t)
	if reply := none.callShellTool(t, map[string]any{"command": "ls"}); !reply.result.IsError {
		t.Fatalf("worker without a shell: %q", reply.text())
	}
}
