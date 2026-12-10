//go:build darwin

package sandbox

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// A Run Script build phase runs as a child of xcodebuild, under the same
// profile: it cannot write outside the worktree and the private
// directories, nor reach a host on the network.
func TestRunSimulatorTestDeniesWritesOutsideAndTheNetwork(t *testing.T) {
	outside, _ := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	command := hostCommand(t, "")
	command.Command = "touch in-worktree " + command.TempDir.Path() + "/in-temp; touch " + outside + "/escaped; nc -z -w 2 192.0.2.1 443"

	run, err := RunSimulatorTest(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{filepath.Join(command.Worktree, "in-worktree"), filepath.Join(command.TempDir.Path(), "in-temp")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the command could not write %s: %s", path, run.Stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped")); err == nil {
		t.Error("the command wrote outside the worktree and the private directories")
	}
	if !hasDenial(run, "file-write-create", filepath.Join(outside, "escaped")) {
		t.Errorf("denials %v lack the write outside", run.Denials)
	}
	if run.ExitCode == 0 || !hasDenial(run, "network-outbound", ":443") {
		t.Errorf("exit code %d, denials %v lack the connection to port 443", run.ExitCode, run.Denials)
	}
}

func TestRunSimulatorTestDeniesOtherUnixSockets(t *testing.T) {
	path := filepath.Join(sandboxtest.HostTempDir(t), "service.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	path, _ = filepath.EvalSymlinks(path)

	run, err := RunSimulatorTest(context.Background(), hostCommand(t, "nc -U "+path+" < /dev/null"))
	if err != nil {
		t.Fatal(err)
	}
	if !hasDenial(run, "network-outbound", path) {
		t.Errorf("denials %v lack the socket %s", run.Denials, path)
	}
}

// Core Foundation's home is the private one, so SwiftPM's caches stay out
// of the user's Library; the simulators are reachable through it.
func TestRunSimulatorTestGivesCoreFoundationAPrivateHome(t *testing.T) {
	command := hostCommand(t, `printf '%s\n' "$CFFIXED_USER_HOME" "$SWIFTPM_MODULECACHE_OVERRIDE"; readlink "$CFFIXED_USER_HOME/Library/Developer/CoreSimulator"`)

	run, err := RunSimulatorTest(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(run.Stdout), "\n")
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	if len(lines) != 3 || !strings.HasPrefix(lines[0], command.TempDir.Path()+"/") ||
		!strings.HasPrefix(lines[1], command.CacheDir.Path()+"/") || lines[2] != filepath.Join(home, "Library/Developer/CoreSimulator") {
		t.Errorf("stdout = %q, stderr %q", run.Stdout, run.Stderr)
	}
}

// The process information xcodebuild needs about the test runner does not
// open other processes' arguments and environment.
func TestSimulatorTestRulesKeepOtherProcessesArgumentsClosed(t *testing.T) {
	sandboxtest.AssertArgumentsClosed(t, "(version 1)(allow default)"+EscapeRules()+simulatorTestRules(hostPaths{home: "/Users/nobody"}))
}

// The simulator rules allow reading CoreSimulator's home; an env file
// there stays unreadable, because its deny comes after them.
func TestRunSimulatorTestCannotReadAnEnvFileUnderCoreSimulator(t *testing.T) {
	home := sandboxtest.HostTempDir(t)
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "Library", "Developer", "CoreSimulator")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "db.env"), []byte("DB_PASSWORD=secret-db-password\n"), 0600); err != nil {
		t.Fatal(err)
	}
	envFile, err := ResolveEnvFile(filepath.Join(dir, "db.env"), EnvFileRules{})
	if err != nil {
		t.Fatal(err)
	}
	command := hostCommand(t, "/bin/cat "+envFile)
	command.EnvFile = envFile

	run, err := RunSimulatorTest(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(run.Stdout, "DB_PASSWORD") || run.ExitCode == 0 {
		t.Fatalf("the command read the env file: exit %d, stdout %q", run.ExitCode, run.Stdout)
	}
	if !hasDenial(run, "file-read-data", envFile) {
		t.Errorf("denials %v lack the env file", run.Denials)
	}
}
