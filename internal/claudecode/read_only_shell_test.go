//go:build darwin

package claudecode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// readOnlyCacheLauncher is a read-only worker's launcher with fixture
// caches in a fixture home, outside the user's temporary directory.
func readOnlyCacheLauncher(t *testing.T) (launcher, sandboxtest.DependencyCaches) {
	t.Helper()
	root := sandboxtest.HostTempDir(t)
	checkout, home := filepath.Join(root, "checkout"), filepath.Join(root, "home")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	caches := sandboxtest.NewDependencyCaches(t, home)
	scope := &sandbox.Scope{Checkout: checkout, LookPath: exec.LookPath, DependencyCaches: sandbox.DependencyCaches(nil)}
	return launcher{checkout: checkout, role: worker.ReadOnly, readOnlyScope: scope}, caches
}

func askReadOnly(t *testing.T, launch launcher, tool, input string) controlDecision {
	t.Helper()
	stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	defer reply.Close()

	request := controlRequest{ToolName: tool, ToolUseID: "toolu_1", Input: json.RawMessage(input)}
	if err := stream.requestPermission("1", request, launch, nil); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Response struct{ Response controlDecision }
	}
	if err := json.NewDecoder(reply).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response.Response.Response
}

func bashInput(command string) string {
	input, _ := json.Marshal(map[string]string{"command": command})
	return string(input)
}

// A read-only worker lists and prints a member of a jar in the caches and
// runs javap on a class in it: Better Orchestrator runs each in the
// read-only host sandbox and hands the output to the model in the denial
// of Claude Code's own run.
func TestReadOnlyWorkerLooksIntoArchivesInTheDependencyCaches(t *testing.T) {
	launch, caches := readOnlyCacheLauncher(t)
	for command, want := range map[string]string{
		"unzip -l " + caches.Jar:                                   "com/example/Fixture.class",
		"unzip -p " + caches.Jar + " README.txt":                   sandboxtest.DependencyCacheMarker,
		"javap -cp " + caches.Jar + " " + sandboxtest.FixtureClass: "public class " + sandboxtest.FixtureClass,
	} {
		decision := askReadOnly(t, launch, "Bash", bashInput(command))
		if decision.Behavior != "deny" || !strings.Contains(decision.Message, "exit code 0") || !strings.Contains(decision.Message, want) {
			t.Errorf("%s: decision = %+v", command, decision)
		}
	}
}

// Every other command, form, path and tool is refused outright.
func TestReadOnlyWorkerRunsNothingElse(t *testing.T) {
	launch, caches := readOnlyCacheLauncher(t)
	extracted := filepath.Join(launch.checkout, "out")
	for _, command := range []string{
		"ls", "pwd", "cat " + caches.Text, "unzip -o " + caches.Jar + " -d " + extracted, "unzip -lo " + caches.Jar,
		"unzip -l " + caches.Jar + " | head", "unzip -p " + caches.Settings[0], "javap -J-version " + caches.Class,
		"unzip -l $HOME/.m2/repository/com/example/fixture/1.0/fixture-1.0.jar", "bash -c 'unzip -l " + caches.Jar + "'",
	} {
		decision := askReadOnly(t, launch, "Bash", bashInput(command))
		if decision.Behavior != "deny" || !strings.Contains(decision.Message, "refused the command") {
			t.Errorf("%s: decision = %+v", command, decision)
		}
	}
	background := `{"command":"unzip -l ` + caches.Jar + `","run_in_background":true}`
	if decision := askReadOnly(t, launch, "Bash", background); decision.Behavior != "deny" || !strings.Contains(decision.Message, "refused") {
		t.Errorf("background: decision = %+v", decision)
	}
	read := `{"file_path":"` + caches.Settings[0] + `"}`
	if decision := askReadOnly(t, launch, "Read", read); decision.Behavior != "deny" {
		t.Errorf("Read outside the granted directories: decision = %+v", decision)
	}
	if _, err := os.Stat(extracted); err == nil {
		t.Error("an extraction wrote into the checkout")
	}
}

// A read-only worker gets Bash only with caches, asks for every command
// and is told which ones run.
func TestReadOnlyWorkerGetsBashOnlyWithTheCaches(t *testing.T) {
	launch, _ := readOnlyCacheLauncher(t)
	session := &Session{role: worker.ReadOnly, launch: launch}
	arguments := strings.Join(session.command(t.Context()).Args, " ")
	if !strings.Contains(arguments, "--tools Bash,Glob,Grep,Read --permission-mode default --permission-prompt-tool stdio") {
		t.Errorf("arguments = %s", arguments)
	}
	plain := &Session{role: worker.ReadOnly}
	if arguments := strings.Join(plain.command(t.Context()).Args, " "); !strings.Contains(arguments, "--tools Glob,Grep,Read --permission-mode plan") {
		t.Errorf("arguments without caches = %s", arguments)
	}

	permissions := readDirectoryPermissions(t, worker.Role(readOnlyShellRole), nil)
	if !reflect.DeepEqual(permissions["ask"], []string{"Bash"}) || slices.Contains(permissions["allow"], "Bash") {
		t.Errorf("permissions = %+v, want every command asked", permissions)
	}
}
