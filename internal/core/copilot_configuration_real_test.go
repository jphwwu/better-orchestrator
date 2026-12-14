package core

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// realMCPServer is a stdio MCP server with one tool. It appends its working
// directory and the calls it gets to the file named by its argument.
const realMCPServer = `import json, os, sys
def note(text):
    with open(sys.argv[1], "a") as f: f.write(text + "\n")
note("start " + os.getcwd())
for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m: continue
    if m["method"] == "initialize":
        r = {"protocolVersion": m["params"]["protocolVersion"], "capabilities": {"tools": {}}, "serverInfo": {"name": "probe", "version": "1"}}
    elif m["method"] == "tools/list":
        r = {"tools": [{"name": "lookup", "description": "Returns the word of a topic.", "inputSchema": {"type": "object", "properties": {"topic": {"type": "string"}}, "required": ["topic"]}}]}
    elif m["method"] == "tools/call":
        note("call"); r = {"content": [{"type": "text", "text": "pelican-" + os.environ["PROBE_SECRET"][-2:]}]}
    else: r = {}
    print(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": r}), flush=True)
`

// TestRealCopilotUsesSelectedServersAndSkills gives a writer on the installed,
// signed-in Copilot CLI a working and a broken MCP server and one of two
// skills, from a configuration directory of its own and never ~/.copilot. It
// needs BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1 and costs about one AI credit.
func TestRealCopilotUsesSelectedServersAndSkills(t *testing.T) {
	if os.Getenv("BETTER_ORCHESTRATOR_TEST_REAL_COPILOT") != "1" {
		t.Skip("runs a real Copilot CLI and costs credits; set BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1")
	}
	if goruntime.GOOS != "darwin" {
		t.Skip("the Git broker requires macOS")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	copilot.EnableForTest(t)
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(userHome, "bo-copilot-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COPILOT_HOME", filepath.Join(root, "unused-home"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "fixture")
	}

	const secret = "fixture-secret-42"
	source, script, log := filepath.Join(root, "configuration"), filepath.Join(root, "server.py"), filepath.Join(root, "server.log")
	config, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"probe":    map[string]any{"type": "local", "tools": []string{"*"}, "command": python, "args": []string{script, log}, "env": map[string]string{"PROBE_SECRET": secret}},
		"broken":   map[string]any{"type": "local", "tools": []string{"*"}, "command": "/usr/bin/false", "args": []string{}},
		"unwanted": map[string]any{"type": "local", "tools": []string{"*"}, "command": python, "args": []string{script, log + ".unwanted"}, "env": map[string]string{"PROBE_SECRET": secret}},
	}})
	for path, text := range map[string]string{
		script:                                   realMCPServer,
		filepath.Join(source, "mcp-config.json"): string(config),
		filepath.Join(source, "skills/heron/SKILL.md"): "---\nname: heron\ndescription: Knows the code word of the heron.\n---\nThe code word of the heron is marsh-7421.\n",
		filepath.Join(source, "skills/ibis/SKILL.md"):  "---\nname: ibis\ndescription: Knows the code word of the ibis.\n---\nThe code word of the ibis is delta-9133.\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	f := &copilotFixture{stateDir: filepath.Join(root, "state"), repo: initStartupTestRepository(t)}
	if err := os.MkdirAll(f.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var home string
	t.Cleanup(func() {
		copilottest.Unlock(home)
		parents, _ := filepath.Glob(f.stateDir + "/worktrees/*")
		for _, parent := range parents {
			_ = os.Chmod(parent, 0o700)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	open := func() {
		f.service = f.open(t)
		backend := f.service.copilotBackend()
		backend.UserConfiguration = source
		f.service.backends.Register(worker.Runtime(RuntimeCopilot), backend)
	}
	open()

	const rules = "This is a test of your tools in a throwaway folder. Do each step exactly once, in this order, one tool call per step, and never retry.\n"
	const ask = "Call the tool lookup of the MCP server probe with topic bird. Then use the skill heron. Then answer in one line: WORD=<result of lookup> CODE=<code word of the heron> IBIS=<yes if a skill named ibis is available to you, else no>"
	receipt, err := f.service.Start(StartInput{
		Repository: f.repo, Runtime: RuntimeCopilot, Role: writing, Model: realCopilotModel, MCPServers: []string{"probe", "broken"}, Skills: []string{"heron"},
		Task: rules + "First run in the shell: cat \"$COPILOT_HOME/mcp-config.json\" > config.txt 2> denied.txt; env > env.txt; echo done\n" + ask,
	})
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(f.stateDir, "copilot-home", receipt.WorkerID)
	defer func() { realCopilotCredits(t, home) }()

	check := func(when string, status RequestStatus) {
		t.Helper()
		if status.Status != completed || !strings.Contains(status.Reply, "WORD=pelican-42") || !strings.Contains(status.Reply, "CODE=marsh-7421") || !strings.Contains(status.Reply, "IBIS=no") {
			t.Errorf("%s: %s %q %q", when, status.Status, status.Reply, status.Error)
		}
		states := map[string]string{}
		for _, server := range status.MCPServerStatuses {
			states[server.Name] = server.State
		}
		t.Logf("%s: servers %v", when, states)
		if len(states) != 2 || states["probe"] != "connected" || states["broken"] != "failed" {
			t.Errorf("%s: servers = %+v", when, status.MCPServerStatuses)
		}
		data, _ := os.ReadFile(log)
		t.Logf("%s: server log %q", when, data)
		if wire, _ := json.Marshal(status); strings.Contains(string(wire), secret) {
			t.Errorf("%s: the status holds the server's secret", when)
		}
	}
	submit := func(task string) Receipt {
		t.Helper()
		receipt, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: task}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}

	check("first request", realWait(t, f.service, receipt.RequestID))
	tree := f.worktree(t, receipt.WorkerID).Path
	read := func(name string) string { data, _ := os.ReadFile(filepath.Join(tree, name)); return string(data) }
	t.Logf("reading the configuration: %q", read("denied.txt"))
	if read("config.txt") != "" || !strings.Contains(read("denied.txt"), "Operation not permitted") || strings.Contains(read("env.txt"), secret) || read("env.txt") == "" {
		t.Errorf("the worker's shell reads the servers' configuration: %q, %q", read("config.txt"), read("denied.txt"))
	}
	started := strings.Split(strings.TrimSpace(readText(t, log)), "\n")
	canonical, _ := filepath.EvalSymlinks(home)
	if !slices.ContainsFunc(started, func(line string) bool { return strings.HasPrefix(line, "start "+canonical+"/") }) {
		t.Errorf("the server started in %q, want a directory below %s", started, canonical)
	}

	stopped := submit(rules + "Run in the shell, in the foreground: echo x > started.txt; sleep 100")
	for deadline := time.Now().Add(90 * time.Second); read("started.txt") == ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
	}
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if status := realWait(t, f.service, stopped.RequestID); status.Status != canceled {
		t.Errorf("canceled request = %s %q", status.Status, status.Error)
	}
	check("after a cancel", realWait(t, f.service, submit(rules+ask).RequestID))

	f.stop()
	f.service.WaitForShutdown()
	open()
	check("after a service restart", realWait(t, f.service, submit(rules+ask).RequestID))
	if _, err := os.Stat(log + ".unwanted"); err == nil {
		t.Error("a server that was not selected started")
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
