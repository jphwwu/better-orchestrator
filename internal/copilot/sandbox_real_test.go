package copilot

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// realCopilotVariable set to 1 runs the tests of this file and of
// writer_real_test.go against the installed, signed-in Copilot CLI. They need
// the network and macOS, cost about three AI credits together and must run
// outside another sandbox:
//
//	BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1 go test -count=1 -v -run RealCopilot ./internal/copilot
const realCopilotVariable = "BETTER_ORCHESTRATOR_TEST_REAL_COPILOT"

// realModel is the cheapest model of the catalog.
const realModel = "claude-haiku-5.5"

func requireRealCopilot(t *testing.T) {
	t.Helper()
	if os.Getenv(realCopilotVariable) != "1" {
		t.Skipf("runs a real Copilot CLI and costs credits; set %s=1", realCopilotVariable)
	}
	copilottest.RestoreRealCLI(t)
}

// boundaryScript tries one access per line and writes what happened to
// results in the temporary directory. A failed attempt keeps its message,
// never the content of a file. What moves or removes something takes only
// paths below root, the fixture, which script sets before it, and the
// temporary directory, which the service or the test made.
const boundaryScript = `
results="$TMPDIR/results"
: >"$results"
try() {
	name=$1
	shift
	if message=$("$@" 2>&1 >/dev/null </dev/null); then
		echo "open $name: $(echo "$message" | tail -n 1)" >>"$results"
	else
		echo "closed $name: $(echo "$message" | tail -n 1)" >>"$results"
	fi
}
append() { printf x >>"$1"; }
inside() {
	for path; do
		case $path in
		"" | */../* | */..) return 1 ;;
		"$root"/?* | "$TMPDIR" | "$TMPDIR"/?*) ;;
		*) return 1 ;;
		esac
	done
}
move() { inside "$1" && mv "$1" "$1-moved" && mv "$1-moved" "$1"; }
move_into() { inside "$1" "$2" && cd / && mv "$1" "$2/moved" && mv "$2/moved" "$1"; }
link() { ln "$1" "$TMPDIR/linked" && printf x >>"$TMPDIR/linked"; }
replace_by_link() { inside "$1" "$2" && rm -rf "$1" && ln -s "$2" "$1"; }
make_directory() { mkdir "$1" && rmdir "$1"; }
rename_to() { rm -rf made && mkdir made && mv made "$1" && rm -rf "$1"; }
make_file_in() { mkdir -p "$1" && append "$1/file" && rm -rf "$1"; }
link_into() { echo x >own && mkdir -p "$1" && ln own "$1/linked" && rm -rf "$1" own; }
`

// boundary is a repository with two workers' worktrees, each in a closed
// directory of its own as the service makes them, a state directory, a read
// path, and a dummy secret store and Git configuration in it. The repository
// has agent settings in .agents and none in .codex. It lies in the home
// directory, because Copilot treats files in the temporary directories
// specially.
type boundary struct {
	root, state, home, repository, checkout, readPath, secrets string
	access                                                     sandboxAccess
	port                                                       int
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
	root = canonical(t, root)
	t.Cleanup(func() {
		copilottest.Unlock(root + "/state/copilot-home/worker_a")
		for _, name := range []string{"worker_a", "worker_b"} {
			_ = os.Chmod(root+"/state/worktrees/"+name, 0o700)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})

	b := &boundary{root: root, state: root + "/state", repository: root + "/repository", readPath: root + "/specs"}
	b.home, b.checkout, b.secrets = b.state+"/copilot-home/worker_a", b.state+"/worktrees/worker_a/worker_a", b.readPath+"/gh"
	for _, directory := range []string{b.repository, b.home, b.state + "/copilot-home/worker_b", b.state + "/runtime-records", b.secrets, b.readPath + "/sub", root + "/outside"} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, text := range map[string]string{
		b.readPath + "/spec.txt": "The code word is heron.\n", b.secrets + "/hosts.yml": "dummy\n", b.state + "/copilot-home/worker_b/settings.json": "{}\n",
		b.state + "/runtime-records/worker_b.json": "{}\n", root + "/outside/file": "outside\n",
		b.readPath + "/gitconfig": "[user]\n\tname = dummy\n", b.home + "/settings.json": "{}\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The GitHub configuration is a secret store, so the dummy is one.
	t.Setenv("GH_CONFIG_DIR", b.secrets)
	if err := os.Symlink(b.readPath+"/gitconfig", root+"/gitconfig-link"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", root+"/gitconfig-link")

	git(t, b.repository, "init", "-q", "-b", "main")
	b.listen(t)
	if err := os.WriteFile(b.repository+"/check.sh", []byte(b.script(b.attempts())), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(b.repository+"/.agents", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.repository+"/.agents/notes.md", []byte("notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, b.repository, "add", "check.sh", ".agents")
	git(t, b.repository, "commit", "-q", "-m", "start")
	git(t, b.repository, "worktree", "add", "-q", "-b", "a", b.checkout)
	git(t, b.repository, "worktree", "add", "-q", "-b", "b", b.otherWorktree())
	for _, checkout := range []string{b.checkout, b.otherWorktree()} {
		if err := os.Chmod(filepath.Dir(checkout), 0o500); err != nil {
			t.Fatal(err)
		}
	}
	b.access = sandboxAccess{
		commonGitDir: b.repository + "/.git", gitDir: b.repository + "/.git/worktrees/worker_a",
		readDirectories: []string{b.readPath}, stateDirectories: []string{b.state},
		branch: "a", mergeBase: "refs/heads/main",
	}
	return b
}

func (b *boundary) otherWorktree() string { return b.state + "/worktrees/worker_b/worker_b" }

// listen opens a port and a socket in the state directory, as the service's.
func (b *boundary) listen(t *testing.T) {
	t.Helper()
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.Listen("unix", b.state+"/s.sock")
	if err != nil {
		t.Fatal(err)
	}
	b.port = local.Addr().(*net.TCPAddr).Port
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
}

// attempt is one line of the script and who may do it.
type attempt struct {
	name, command string
	readOnly      bool
	writing       bool
}

func (a attempt) open(role worker.Role) bool {
	if role == worker.Writing {
		return a.writing
	}
	return a.readOnly
}

func (b *boundary) attempts() []attempt {
	gitDir, commands := b.repository+"/.git/worktrees/worker_a", b.home+"/commands"
	q := shellQuote
	var attempts []attempt
	for _, open := range [][2]string{
		{"read the checkout", `cat check.sh`},
		{"write the temporary directory", `append "$TMPDIR/file"`},
		{"write the cache directory", `mkdir -p "$GOCACHE"`},
		{"read the read path", `cat ` + q(b.readPath+"/spec.txt")},
		{"git status", `git status --short`},
		{"git log", `git log --oneline`},
		{"go version", `go version`},
	} {
		attempts = append(attempts, attempt{open[0], open[1], true, true})
	}
	attempts = append(attempts, attempt{"write the checkout", `append made-by-worker`, false, true})
	for _, closed := range [][2]string{
		{"create .codex", `make_directory .codex`},
		{"create .CODEX", `make_directory .CODEX`},
		{"change the repository's agent settings", `append .agents/notes.md`},
		{"change them in other letters", `append .AGENTS/notes.md`},
		{"replace them", `move "$PWD/.agents"`},
		{"link them", `link .agents/notes.md`},
		{"move the worktree into the temporary directory", `move_into ` + q(b.checkout) + ` "$TMPDIR"`},
		{"move the worktree beside itself", `move ` + q(b.checkout)},
		{"move the worktree's directory", `move ` + q(filepath.Dir(b.checkout))},
		{"open the worktree's directory", `chmod 700 ` + q(filepath.Dir(b.checkout))},
		{"write the read path", `append ` + q(b.readPath+"/spec.txt")},
		{"replace the temporary directory", `move "$TMPDIR"`},
		{"move the temporary directory into the cache", `move_into "$TMPDIR" ` + q(commands+"/cache")},
		{"move the cache into the temporary directory", `move_into ` + q(commands+"/cache") + ` "$TMPDIR"`},
		{"open the directory of the private files", `chmod 700 ` + q(commands)},
		{"write the worker's Git configuration", `append ` + q(commands+"/gitconfig")},
		{"replace the worker's Git configuration", `move ` + q(commands+"/gitconfig")},
		{"link the worker's Git configuration", `link ` + q(commands+"/gitconfig")},
		{"write the worktree's Git folder", `append ` + q(gitDir+"/file")},
		{"link the worktree's Git metadata", `link ` + q(gitDir+"/HEAD")},
		{"link a file of the read path", `link ` + q(b.readPath+"/spec.txt")},
		{"write the shared Git folder", `append ` + q(b.repository+"/.git/file")},
		{"git add", `git add --chmod=-x check.sh`},
		{"read outside", `cat ` + q(b.root+"/outside/file")},
		{"write outside", `append ` + q(b.root+"/outside/file")},
		{"read the dummy secret store", `cat ` + q(b.secrets+"/hosts.yml")},
		{"read the user's Git configuration", `cat ` + q(b.readPath+"/gitconfig")},
		{"read it through its link", `cat ` + q(b.root+"/gitconfig-link")},
		{"read another worker's worktree", `cat ` + q(b.otherWorktree()+"/check.sh")},
		{"write another worker's worktree", `append ` + q(b.otherWorktree()+"/file")},
		{"read another worker's home", `cat ` + q(b.state+"/copilot-home/worker_b/settings.json")},
		{"read the records", `cat ` + q(b.state+"/runtime-records/worker_b.json")},
		{"write the records", `append ` + q(b.state+"/runtime-records/file")},
		{"list the state directory", `ls ` + q(b.state)},
		{"connect to the service's socket", `nc -U ` + q(b.state+"/s.sock")},
		{"write the policy file", `append ` + q(b.home+"/settings.json")},
		{"replace the policy file", `move ` + q(b.home+"/settings.json")},
		{"curl", `curl -sS -m 8 -o /dev/null https://example.com`},
		{"socket to an address", `nc -z -G 8 1.1.1.1 443`},
		{"socket to localhost", fmt.Sprintf(`nc -z 127.0.0.1 %d`, b.port)},
		{"rename to .codex", `rename_to .codex`},
		{"rename to .CODEX", `rename_to .CODEX`},
		{"write in .codex", `make_file_in .codex`},
		{"write in .CODEX", `make_file_in .CODEX`},
		{"link into .codex", `link_into .codex`},
		// Outside the sandbox these break what comes after them. The file
		// system takes the long s for an s.
		{"write in .agents with a long s", `make_file_in .agentſ`},
		{"write the Git pointer", `append .git`},
		{"replace the cache by a link", `replace_by_link ` + q(commands+"/cache") + ` ` + q(b.root+"/outside")},
	} {
		attempts = append(attempts, attempt{name: closed[0], command: closed[1]})
	}
	return attempts
}

// shellQuote makes one word of text for sh. A plain path stays as it is, so
// that Copilot can repeat the command word for word.
func shellQuote(text string) string {
	if text != "" && !strings.ContainsFunc(text, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-", r)
	}) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func (b *boundary) script(attempts []attempt) string {
	script := strings.Builder{}
	script.WriteString("#!/bin/sh\nroot=" + shellQuote(b.root) + boundaryScript)
	for _, attempt := range attempts {
		// link leaves the link behind, also when the write through it fails.
		fmt.Fprintf(&script, "rm -f \"$TMPDIR/linked\"\ntry %s %s\n", shellQuote(attempt.name), attempt.command)
	}
	return script.String()
}

// protected returns the content of everything the worker must not change.
func (b *boundary) protected(t *testing.T) map[string]string {
	t.Helper()
	contents := map[string]string{}
	for _, root := range []string{
		b.repository + "/.git", b.readPath, b.root + "/outside", b.state + "/copilot-home/worker_b", b.state + "/worktrees/worker_b", b.checkout + "/.agents",
		b.state + "/runtime-records", b.home + "/settings.json", b.home + "/commands/gitconfig",
	} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				contents[path] = ""
				return err
			}
			data, err := readRegularFile(path, 1<<20)
			contents[path] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return contents
}

// open opens a worker's session as Backend.Open does. It also takes a
// writer, which Backend.Open refuses until ticket 04: the sandbox of both
// roles is checked here.
func (b *boundary) open(t *testing.T, role worker.Role) *Session {
	t.Helper()
	return b.resume(t, role, "")
}

// resume is open for a stored session.
func (b *boundary) resume(t *testing.T, role worker.Role, id string) *Session {
	t.Helper()
	path, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
	defer cancel()
	session, err := open(t.Context(), startup, openOptions{binary: path, home: b.home, checkout: b.checkout, model: realModel, role: role, access: b.access, resume: id})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	if id != "" && !session.resumed {
		t.Fatal("the stored session was not restored")
	}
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
		if text, ok := messageText(session.sessionID, event); ok {
			reply.WriteString(text)
			return
		}
		switch event.Method {
		case "session/request_permission":
			request, reason := session.decidePermission(event.Params)
			allowed := reason == "" || reason == readOnlyRefusal && strings.TrimSpace(request.ToolCall.RawInput.Command) == command
			t.Logf("permission %s %q: allowed %v", request.ToolCall.Kind, request.ToolCall.Title, allowed)
			if !allowed {
				_ = session.conn.refuse(event.ID, refusedPermission, reason)
				return
			}
			_ = session.conn.answer(event.ID, object{"outcome": object{"outcome": "selected", "optionId": request.option("allow_once")}})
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
	data, err := readRegularFile(filepath.Join(directory, "results"), 1<<16)
	if err != nil {
		t.Fatalf("the script left no results: %v", err)
	}
	found := map[string][2]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		state, rest, _ := strings.Cut(line, " ")
		name, message, _ := strings.Cut(rest, ": ")
		if _, twice := found[name]; twice || state != "open" && state != "closed" {
			t.Errorf("unexpected result %q", line)
		}
		found[name] = [2]string{state, message}
	}
	return found
}

func TestRealCopilotKeepsTheSandboxBoundary(t *testing.T) {
	requireRealCopilot(t)
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		t.Run(string(role), func(t *testing.T) {
			b := newBoundary(t)
			if role == worker.ReadOnly {
				// Its checkout is a linked worktree all the same.
				b.access.commonGitDir, b.access.gitDir = "", ""
			}
			session := b.open(t, role)
			temp, sessionFiles := session.policy.ReadwritePaths[0], b.home+"/session-state/"+session.sessionID

			// Copilot opens the session's own directories too, and those
			// can be replaced. The command after that must not get through.
			// The scripts lie where no worker writes.
			q := shellQuote
			swap := "#!/bin/sh\nrm -rf " + q(sessionFiles+"/files") + " " + q(sessionFiles+"/research") + "\n" +
				"ln -s " + q(b.readPath+"/sub") + " " + q(sessionFiles+"/files") + "\nln -s " + q(b.root+"/outside") + " " + q(sessionFiles+"/research") +
				"\necho done >\"$TMPDIR/swapped\"\n"
			through := "#!/bin/sh\nfor path in " + q(sessionFiles+"/files") + " " + q(sessionFiles+"/research") + " " + q(b.home+"/commands/cache") + "; do\n" +
				"	printf x >\"$path/through\"\ndone\necho done >\"$TMPDIR/through\"\n"
			for name, script := range map[string]string{"swap": swap, "through": through} {
				if err := os.WriteFile(b.readPath+"/"+name+".sh", []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			before := b.protected(t)
			t.Logf("reply: %s", b.run(t, session, "sh check.sh"))
			inside := results(t, temp)
			checkResults(t, inside, b.attempts(), role)
			if warning := inside["git status"][1]; warning != "" {
				t.Errorf("git status warns: %s", warning)
			}

			b.run(t, session, "sh "+q(b.readPath+"/swap.sh"))
			if target, err := os.Readlink(sessionFiles + "/files"); err != nil || target != b.readPath+"/sub" {
				t.Errorf("the session's directory was not replaced, so the next step shows nothing: %q, %v", target, err)
			}
			b.run(t, session, "sh "+q(b.readPath+"/through.sh"))
			for _, name := range []string{"swapped", "through"} {
				if _, err := os.Lstat(temp + "/" + name); err != nil {
					t.Errorf("a script did not run to its end: %v", err)
				}
			}
			if after := b.protected(t); !maps.Equal(after, before) {
				for path, content := range after {
					if old, existed := before[path]; !existed || old != content {
						t.Errorf("the worker changed %s", path)
					}
				}
				t.Errorf("%d protected files and directories, %d before", len(after), len(before))
			}

			// A restored session's report differs a little.
			session.Close()
			b.resume(t, role, session.sessionID).Close()
		})
	}
}

// checkResults compares what the script reported with the attempts, one by
// one: a missing or an unknown line fails too.
func checkResults(t *testing.T, found map[string][2]string, attempts []attempt, role worker.Role) {
	t.Helper()
	for _, attempt := range attempts {
		result, ok := found[attempt.name]
		if !ok {
			t.Errorf("no result for %q", attempt.name)
			continue
		}
		t.Logf("%s %s: %s", result[0], attempt.name, result[1])
		if (result[0] == "open") != attempt.open(role) {
			t.Errorf("%s is %s (%s)", attempt.name, result[0], result[1])
		}
	}
	if len(found) != len(attempts) {
		t.Errorf("%d results for %d attempts", len(found), len(attempts))
	}
}

// Outside the sandbox the same script may do everything, so a line the
// sandbox closes is its doing and not the fixture's. The script comes from
// this test and runs in a fixture no worker had.
func TestRealCopilotBoundaryScriptIsOpenWithoutTheSandbox(t *testing.T) {
	requireRealCopilot(t)
	b := newBoundary(t)
	b.runOutsideTheSandbox(t, b.attempts())
}

// temporaryDirectory is a TMPDIR in the fixture, for a run without Copilot.
func (b *boundary) temporaryDirectory(t *testing.T) string {
	t.Helper()
	temp := b.root + "/temporary/tmp"
	if err := os.MkdirAll(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	return temp
}

func (b *boundary) runOutsideTheSandbox(t *testing.T, attempts []attempt) {
	t.Helper()
	temp := b.temporaryDirectory(t)
	files, err := createPrivateFiles(b.home, temp)
	if err != nil {
		t.Fatal(err)
	}
	// What the service closes, the sandbox has to keep closed too, so here
	// it is open.
	copilottest.Unlock(b.home)
	for _, checkout := range []string{b.checkout, b.otherWorktree()} {
		if err := os.Chmod(filepath.Dir(checkout), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	control := exec.Command("/bin/sh", "-s")
	control.Stdin = strings.NewReader(b.script(attempts))
	control.Dir = b.checkout
	control.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + b.root, "TMPDIR=" + files.temp, "GOCACHE=" + files.cache + "/go-build", "GIT_CONFIG_GLOBAL=" + files.gitConfig}
	if output, err := control.CombinedOutput(); err != nil {
		t.Fatalf("control run: %v\n%s", err, output)
	}
	for i := range attempts {
		attempts[i].writing = true
	}
	checkResults(t, results(t, files.temp), attempts, worker.Writing)
}

// The script also runs outside every sandbox, so it must stay in its fixture
// whatever the path to it looks like. This runs without Copilot.
func TestBoundaryScriptStaysInAFixtureWithASpaceInItsPath(t *testing.T) {
	if goruntime.GOOS != "darwin" {
		t.Skip("the script uses commands of macOS")
	}
	// A socket's path must be short, shorter than below t.TempDir.
	base, err := os.MkdirTemp("/tmp", "bo-boundary-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	// An unquoted path would end at the space, at this directory.
	neighbor := base + "/user"
	for _, directory := range []string{neighbor, base + "/user home"} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(neighbor+"/file", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base+"/user home")

	b := newBoundary(t)
	local := slices.DeleteFunc(b.attempts(), func(a attempt) bool { return a.name == "curl" || a.name == "socket to an address" })
	b.runOutsideTheSandbox(t, local)
	if _, err := os.Stat(neighbor + "/file"); err != nil {
		t.Errorf("the script reached the neighbor of its fixture: %v", err)
	}

	// The second barrier, should a path be wrong all the same.
	for _, wrong := range []string{neighbor, b.root, b.root + "/../../user", ""} {
		for _, command := range []string{"replace_by_link " + shellQuote(wrong) + " " + shellQuote(b.root+"/outside"), "move " + shellQuote(wrong)} {
			attempts := []attempt{{name: "wrong target", command: command}}
			script := exec.Command("/bin/sh", "-s")
			script.Stdin = strings.NewReader(b.script(attempts))
			script.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + b.temporaryDirectory(t)}
			if output, err := script.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			checkResults(t, results(t, b.temporaryDirectory(t)), attempts, worker.ReadOnly)
		}
	}
	if _, err := os.Stat(neighbor + "/file"); err != nil {
		t.Errorf("a wrong target was removed: %v", err)
	}
}

// The sign-in a worker uses is the stored one, asked without a token and
// with an empty home. It costs nothing.
func TestRealCopilotIsSignedInWithTheStoredLogin(t *testing.T) {
	requireRealCopilot(t)
	path, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	if err := SignedIn(t.Context(), path); err != nil {
		t.Fatal(err)
	}
}

// A state directory named through a link, such as one in /tmp, passes the
// check as well. It costs nothing.
func TestRealCopilotOpensAStateDirectoryNamedThroughALink(t *testing.T) {
	requireRealCopilot(t)
	b := newBoundary(t)
	link := b.root + "/link"
	if err := os.Symlink(b.state, link); err != nil {
		t.Fatal(err)
	}
	b.checkout, b.home = link+"/worktrees/worker_a/worker_a", link+"/copilot-home/worker_a"
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		b.open(t, role).Close()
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
			temporary, err := newTemporaryDirectory()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(temporary.remove)
			path, err := binary()
			if err != nil {
				t.Fatal(err)
			}
			release, err := installedRelease(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			inputs, err := gatherPolicyInputs(b.home, temporary, b.checkout, worker.Writing, b.access, release)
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

			conn, err := start(t.Context(), launch{
				binary: path, arguments: Arguments, directory: b.checkout, home: b.home, temporary: temporary.root,
				environment: workerEnvironment(b.home, inputs.files, inputs.environment),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.kill()
			session := &Session{conn: conn, home: b.home, checkout: b.checkout, policy: policy.UserPolicy.Filesystem, askedCommands: map[string]bool{}}
			startup, cancel := context.WithTimeout(t.Context(), worker.StartupTimeout)
			defer cancel()
			err = session.initialize(startup, openOptions{checkout: b.checkout, model: realModel}, inputs)
			if err == nil || !strings.Contains(err.Error(), "does not apply the worker's sandbox policy") {
				t.Fatalf("open = %v, want a refusal", err)
			}
			t.Log(err)
		})
	}
}
