package codex

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCommandHostIdentityUsesParentAndExecutable(t *testing.T) {
	bin, checkout, private := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, workerPolicyFixture), []byte("never"), 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}

	// Each copy runs the same App Server fixture and waits for input.
	start := func(dir, name string) int {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, fixture, 0700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(path, "app-server")
		cmd.Dir = checkout
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = input.Close()
			_ = cmd.Wait()
		})
		return cmd.Process.Pid
	}
	root := start(bin, "codex")
	host := start(bin, "codex-code-mode-host")
	imitation := start(checkout, "codex-code-mode-host")

	session := Session{checkout: checkout, environment: &workerEnvironment{sandbox: private}}
	keep := session.keepAppServerProcesses(root)
	if !keep(host, root) {
		t.Error("the App Server lost its installed command host")
	}
	if keep(imitation, root) || keep(host, imitation) {
		t.Error("a worktree executable or an indirect child was kept")
	}
	session.checkout = bin
	if session.keepAppServerProcesses(root)(host, root) {
		t.Error("an executable inside the writable checkout was trusted")
	}
	physical, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	session.checkout = filepath.Join("/System/Volumes/Data", physical)
	if _, err := os.Stat(session.checkout); err == nil && session.keepAppServerProcesses(root)(host, root) {
		t.Error("the writable checkout was trusted through its data volume alias")
	}
}
