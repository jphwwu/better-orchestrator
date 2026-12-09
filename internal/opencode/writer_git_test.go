package opencode

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Send the shell inputs a writing model supplies through the OpenCode adapter.
func TestWriterGitCommandShapes(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scope := &sandbox.Scope{Checkout: checkout, Commits: true, LookPath: exec.LookPath}
	scope.MessageTemp, err = sandbox.NewPrivateDir(filepath.Join(t.TempDir(), "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	session := Session{checkout: checkout, shellScope: scope}
	for _, command := range []string{
		"git commit -F - <<'END'\nChange\nEND",
		"git commit -F - <<END\nChange\nEND",
		"git commit -F - <<\"END\"\nChange\nEND",
		"git commit -m \"$(cat <<'END'\nChange\nEND\n)\"",
		"git commit -F \"$TMPDIR/message\"",
		"git commit -am Change",
		"git mv a.txt b.txt",
		"git rm a.txt",
	} {
		got, _ := session.shellVerdict(shellInput{Command: command, Cwd: checkout})
		t.Logf("%q: %s", command, got)
		if got == sandbox.DenyCommit {
			t.Log(sandbox.DeclinedGit(command))
		}
		if got != sandbox.Commit {
			t.Errorf("want the Git broker")
		}
	}
}
