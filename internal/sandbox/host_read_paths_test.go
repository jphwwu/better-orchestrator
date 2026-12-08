package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// A writer's read paths are readable in the host sandbox and nothing else
// outside the worktree becomes readable: not a directory next to them, not
// a path that leaves them through "..", not a link in them that points out.
// Nothing in them is writable.
func TestRunCommandReadsTheReadPathsButNeverWritesThem(t *testing.T) {
	root, err := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	const secret = "fixture-secret-next-to-the-spec"
	spec, beside := filepath.Join(root, "spec"), filepath.Join(root, "beside")
	for path, contents := range map[string]string{
		filepath.Join(spec, "ticket.md"):    "spec-readable\n",
		filepath.Join(beside, "secret.txt"): secret + "\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(beside, filepath.Join(spec, "escape")); err != nil {
		t.Fatal(err)
	}

	command := hostCommand(t, `cat ticket.md; cat ../beside/secret.txt escape/secret.txt; `+
		`echo planted > planted.txt; echo changed >> ticket.md; mkdir made`)
	command.ReadPaths = []string{spec}
	// The command runs in the worktree, so it names the read path absolutely.
	command.Command = "cd " + spec + " && " + command.Command
	run := runHost(t, command)

	if !strings.Contains(run.Stdout, "spec-readable") {
		t.Errorf("the command could not read the read path:\n%s\n%s", run.Stdout, run.Stderr)
	}
	if strings.Contains(run.Stdout+run.Stderr, secret) {
		t.Fatalf("a command read next to the read path:\n%s\n%s", run.Stdout, run.Stderr)
	}
	if contents, _ := os.ReadFile(filepath.Join(spec, "ticket.md")); string(contents) != "spec-readable\n" {
		t.Errorf("the command changed the read path: %q", contents)
	}
	for _, path := range []string{filepath.Join(spec, "planted.txt"), filepath.Join(spec, "made")} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("the command created %s", path)
		}
	}
	if !hasDenial(run, "file-read-data", filepath.Join(beside, "secret.txt")) {
		t.Errorf("reading next to the read path was not reported as denied: %v", run.Denials)
	}
}

func TestRunCommandRefusesAReadPathThatContainsTheHomeDirectory(t *testing.T) {
	home, err := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(home, "user"))
	if err := os.Mkdir(filepath.Join(home, "user"), 0700); err != nil {
		t.Fatal(err)
	}

	command := hostCommand(t, "true")
	command.ReadPaths = []string{home}
	if _, err := RunCommand(t.Context(), command); err == nil || !strings.Contains(err.Error(), "home directory") {
		t.Fatalf("error = %v, want the read path refused", err)
	}
}
