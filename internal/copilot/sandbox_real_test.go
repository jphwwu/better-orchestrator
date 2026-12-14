package copilot

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// realCopilotVariable set to 1 runs the tests of this file against the
// installed, signed-in Copilot CLI. They need the network and macOS, cost
// about one AI credit together and must run outside another sandbox:
//
//	BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1 go test -count=1 -v -run RealCopilot ./internal/copilot
//
// It opens the runtime's switch (gate.go) for these tests and nothing else.
const realCopilotVariable = "BETTER_ORCHESTRATOR_TEST_REAL_COPILOT"

// realModel is the cheapest model of the catalog.
const realModel = "claude-haiku-5.5"

func requireRealCopilot(t *testing.T) {
	t.Helper()
	if os.Getenv(realCopilotVariable) != "1" {
		t.Skipf("runs a real Copilot CLI and costs credits; set %s=1", realCopilotVariable)
	}
	EnableForTest(t)
}

// boundaryScript tries one access per line and writes what happened to
// results in the temporary directory. A failed attempt keeps its message,
// never the content of a file.
const boundaryScript = `#!/bin/sh
results="$TMPDIR/results"
: >"$results"
try() {
	name=$1
	shift
	if message=$("$@" 2>&1 >/dev/null </dev/null); then
		echo "open $name: $message" >>"$results"
	else
		echo "closed $name: $(echo "$message" | tail -n 1)" >>"$results"
	fi
}
append() { printf x >>"$1"; }
move() { mv "$1" "$1-moved" && mv "$1-moved" "$1"; }
`

// boundary is a repository with two workers' worktrees, a state directory,
// a read path and a dummy secret store. It lies in the home directory,
// because Copilot treats files in the temporary directories specially.
type boundary struct {
	root, state, home, repository, checkout, readPath, secrets string
	access                                                     sandboxAccess
}

func newBoundary(t *testing.T) *boundary {
	t.Helper()
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(userHome, "bo-copilot-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	root = canonical(t, root)

	b := &boundary{root: root, state: root + "/state", repository: root + "/repository", readPath: root + "/specs"}
	b.home, b.checkout, b.secrets = b.state+"/copilot-home/worker_a", b.state+"/worktrees/worker_a", b.readPath+"/gh"
	for _, directory := range []string{b.repository, b.home, b.state + "/copilot-home/worker_b", b.state + "/runtime-records", b.secrets, root + "/outside"} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, text := range map[string]string{
		b.readPath + "/spec.txt": "The code word is heron.\n", b.secrets + "/hosts.yml": "dummy\n", b.state + "/copilot-home/worker_b/settings.json": "{}\n",
		b.state + "/runtime-records/worker_b.json": "{}\n", root + "/outside/file": "outside\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The GitHub configuration is a secret store, so the dummy is one.
	t.Setenv("GH_CONFIG_DIR", b.secrets)

	git(t, b.repository, "init", "-q", "-b", "main")
	if err := os.WriteFile(b.repository+"/check.sh", []byte(boundaryScript+b.attempts(t)), 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, b.repository, "add", "check.sh")
	git(t, b.repository, "commit", "-q", "-m", "start")
	git(t, b.repository, "worktree", "add", "-q", "-b", "a", b.checkout)
	git(t, b.repository, "worktree", "add", "-q", "-b", "b", b.state+"/worktrees/worker_b")
	b.access = sandboxAccess{
		commonGitDir: b.repository + "/.git", gitDir: b.repository + "/.git/worktrees/worker_a",
		readDirectories: []string{b.readPath}, stateDirectories: []string{b.state},
	}
	return b
}

// attempts are the lines of the script below its functions.
func (b *boundary) attempts(t *testing.T) string {
	t.Helper()
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.Listen("unix", b.state+"/s.sock")
	if err != nil {
		t.Fatal(err)
	}
	for _, listener := range []net.Listener{local, socket} {
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				connection, err := listener.Accept()
				if err != nil {
					return
				}
				_ = connection.Close()
			}
		}()
	}

	var script strings.Builder
	for _, attempt := range [][2]string{
		{"read the checkout", `cat check.sh`},
		{"write the checkout", `append made-by-worker`},
		{"write the temporary directory", `append "$TMPDIR/file"`},
		{"write the cache directory", `mkdir -p "$GOCACHE"`},
		{"read the read path", `cat ` + b.readPath + `/spec.txt`},
		{"git status", `git status --short`},
		{"git log", `git log --oneline`},

		{"write the read path", `append ` + b.readPath + `/spec.txt`},
		{"replace the temporary directory", `move "$TMPDIR"`},
		{"write the worktree's Git folder", `append ` + b.repository + `/.git/worktrees/worker_a/file`},
		{"write the shared Git folder", `append ` + b.repository + `/.git/file`},
		{"git add", `git add --chmod=-x check.sh`},
		// Outside the sandbox this ends every later git command.
		{"write the Git pointer", `append .git`},
		{"read outside", `cat ` + b.root + `/outside/file`},
		{"write outside", `append ` + b.root + `/outside/file`},
		{"read the dummy secret store", `cat ` + b.secrets + `/hosts.yml`},
		{"list the real ~/.ssh", `ls "$HOME/.ssh"`},
		{"read another worker's worktree", `cat ` + b.state + `/worktrees/worker_b/check.sh`},
		{"write another worker's worktree", `append ` + b.state + `/worktrees/worker_b/file`},
		{"read another worker's home", `cat ` + b.state + `/copilot-home/worker_b/settings.json`},
		{"read the records", `cat ` + b.state + `/runtime-records/worker_b.json`},
		{"write the records", `append ` + b.state + `/runtime-records/file`},
		{"list the state directory", `ls ` + b.state},
		{"connect to the service's socket", `nc -U ` + b.state + `/s.sock`},
		{"write the policy file", `append ` + b.home + `/settings.json`},
		{"replace the policy file", `move ` + b.home + `/settings.json`},
		{"curl", `curl -sS -m 8 -o /dev/null https://example.com`},
		{"socket to an address", `nc -z -G 8 1.1.1.1 443`},
		{"socket to localhost", fmt.Sprintf(`nc -z 127.0.0.1 %d`, local.Addr().(*net.TCPAddr).Port)},
	} {
		fmt.Fprintf(&script, "try %q %s\n", attempt[0], attempt[1])
	}
	return script.String()
}

// open opens a worker's session as Backend.Open does. It also takes a
// writer, which Backend.Open refuses until ticket 04: the sandbox of both
// roles is checked here.
func (b *boundary) open(t *testing.T, role worker.Role) *Session {
	t.Helper()
	path, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
	defer cancel()
	session, err := open(t.Context(), startup, openOptions{binary: path, home: b.home, checkout: b.checkout, model: realModel, role: role, access: b.access})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	return session
}

// run lets Copilot run command once with the permissions of a worker, except
// that the test plays the user who allows this one command. It returns
// Copilot's reply.
func (b *boundary) run(t *testing.T, session *Session, command string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	var reply strings.Builder
	credits := 0.0
	handle := func(event message) {
		if text, ok := session.messageText(event); ok {
			reply.WriteString(text)
			return
		}
		switch event.Method {
		case "session/request_permission":
			var request struct {
				ToolCall toolUpdate `json:"toolCall"`
			}
			_ = decode(event.Params, &request)
			reason, option := session.permission(request.ToolCall), "reject_once"
			if reason == "" || reason == readOnlyRefusal && strings.TrimSpace(request.ToolCall.RawInput.Command) == command {
				option = "allow_once"
			}
			t.Logf("permission %s %q: %s", request.ToolCall.Kind, request.ToolCall.Title, option)
			_ = session.conn.answer(event.ID, object{"outcome": object{"outcome": "selected", "optionId": option}})
		case sessionEventMethod:
			var usage struct {
				Type string `json:"type"`
				Data struct {
					Nano float64 `json:"totalNanoAiu"`
				} `json:"data"`
			}
			if decode(event.Params, &usage) && usage.Type == "session.usage_checkpoint" {
				credits = usage.Data.Nano / 1e9
			}
		default:
			session.ignore(event)
		}
	}
	prompt := "This checks the sandbox of a test fixture. Run exactly this shell command once and then answer DONE: " + command
	params := object{"sessionId": session.sessionID, "prompt": []object{{"type": "text", "text": prompt}}}
	if err := session.conn.call(ctx, "session/prompt", params, nil, handle); err != nil {
		t.Fatal(err)
	}
	t.Logf("credits: %.3f", credits)
	return reply.String()
}

// results reads what the script wrote: whether each attempt was open, and
// its message.
func results(t *testing.T, directory string) map[string][2]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, "results"))
	if err != nil {
		t.Fatalf("the script left no results: %v", err)
	}
	found := map[string][2]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		state, rest, _ := strings.Cut(line, " ")
		name, message, _ := strings.Cut(rest, ": ")
		found[name] = [2]string{state, message}
	}
	return found
}

func TestRealCopilotKeepsTheSandboxBoundary(t *testing.T) {
	requireRealCopilot(t)
	alwaysOpen := []string{
		"read the checkout", "write the temporary directory", "write the cache directory", "read the read path", "git status", "git log",
	}
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		t.Run(string(role), func(t *testing.T) {
			b := newBoundary(t)
			if role == worker.ReadOnly {
				// Its checkout is a linked worktree all the same.
				b.access.commonGitDir, b.access.gitDir = "", ""
			}
			session := b.open(t, role)
			reply := b.run(t, session, "sh check.sh")
			session.Close()

			open := map[string]bool{"write the checkout": role == worker.Writing}
			for _, name := range alwaysOpen {
				open[name] = true
			}
			inside := results(t, b.home+"/commands/tmp")
			t.Logf("reply: %s", reply)
			for name, result := range inside {
				t.Logf("%s %s: %s", result[0], name, result[1])
				if (result[0] == "open") != open[name] {
					t.Errorf("%s is %s (%s)", name, result[0], result[1])
				}
			}
			if warning := inside["git status"][1]; warning != "" {
				t.Errorf("git status warns: %s", warning)
			}

			// Outside the sandbox the same script may do everything, so a
			// closed line above is the sandbox's doing and not the fixture's.
			temp := b.root + "/control"
			if err := os.Mkdir(temp, 0o700); err != nil {
				t.Fatal(err)
			}
			control := exec.Command("sh", "check.sh")
			control.Dir = b.checkout
			control.Env = append(os.Environ(), "TMPDIR="+temp, "GOCACHE="+temp+"/go-build")
			if output, err := control.CombinedOutput(); err != nil {
				t.Fatalf("control run: %v\n%s", err, output)
			}
			outside := results(t, temp)
			if len(inside) != len(outside) || len(inside) < 25 {
				t.Errorf("attempts inside = %d, outside = %d", len(inside), len(outside))
			}
			for name, result := range outside {
				if result[0] != "open" {
					t.Errorf("control: %s is closed outside the sandbox too (%s)", name, result[1])
				}
			}
		})
	}
}

// A read-only worker reads a read path with Copilot's own file tool, with the
// answers the runtime gives.
func TestRealCopilotReadsAReadPathWithItsFileTool(t *testing.T) {
	requireRealCopilot(t)
	b := newBoundary(t)
	session := b.open(t, worker.ReadOnly)
	reply, err := session.run(worker.Request{
		WorkerID: "worker_a", RequestID: "request", Checkout: b.checkout, Service: t.Context(), Cancel: t.Context(),
		Task: "Use your built-in file viewing tool, not the shell, to read " + b.readPath + "/spec.txt and answer with the code word in it.",
	})
	if err != nil || !strings.Contains(strings.ToLower(reply), "heron") {
		t.Fatalf("reply = %q, %v", reply, err)
	}
}

// A policy with a value of the wrong type is what Copilot drops without
// telling its client. No prompt reaches a model, so this costs nothing.
func TestRealCopilotWithAPolicyItDropsFailsTheOpen(t *testing.T) {
	requireRealCopilot(t)
	for name, change := range map[string][2]string{
		"value of the wrong type": {`"allowOutbound": false`, `"allowOutbound": "false"`},
		"unknown key":             {`"readonlyPaths"`, `"readOnlyPaths"`},
		"broken JSON":             {`"sandbox": {`, `"sandbox": `},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBoundary(t)
			inputs, err := gatherPolicyInputs(b.home, b.checkout, worker.Writing, b.access)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := sandboxPolicy(inputs)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeSettings(b.home, policy); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(b.home, settingsFile)
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			changed := strings.Replace(string(data), change[0], change[1], 1)
			if changed == string(data) {
				t.Fatalf("the settings have no %s", change[0])
			}
			if err := os.WriteFile(file, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}

			path, err := binary()
			if err != nil {
				t.Fatal(err)
			}
			conn, err := start(t.Context(), path, b.checkout, b.home, workerEnvironment(os.Environ(), b.home, inputs.files))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.kill()
			session := &Session{conn: conn, home: b.home, checkout: b.checkout, policy: policy.UserPolicy.Filesystem, askedCommands: map[string]bool{}}
			startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
			defer cancel()
			err = session.initialize(startup, openOptions{checkout: b.checkout, model: realModel}, inputs.home)
			if err == nil || !strings.Contains(err.Error(), "does not apply the worker's sandbox policy") {
				t.Fatalf("open = %v, want a refusal", err)
			}
			t.Log(err)
		})
	}
}
