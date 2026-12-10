//go:build darwin

package sandbox

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// hostEnvFile writes an env file the host sandbox may use, outside the
// worktree and the private directories, and returns its resolved path. It
// sets HOME to a fixture, so the secret store check never lists the user's
// own stores.
func hostEnvFile(t *testing.T, contents string) string {
	t.Helper()
	t.Setenv("HOME", sandboxtest.HostTempDir(t))
	path := filepath.Join(sandboxtest.HostTempDir(t), "db.env")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	resolved, err := ResolveEnvFile(path, EnvFileRules{})
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

func TestRunCommandSetsTheEnvFileVariablesAndMasksLongValues(t *testing.T) {
	command := hostCommand(t, `printf '%s|%s|' "$DB_USER" "$DB_PASSWORD"; printf 'secret-' >&2; printf 'db-password\n' >&2`)
	command.EnvFile = hostEnvFile(t, "DB_USER=seven77\nDB_PASSWORD=secret-db-password\n")
	var live lockedBuffer
	command.Stderr = &live

	run := runHost(t, command)

	if run.ExitCode != 0 || run.Stdout != "seven77|[masked]|" || run.Stderr != "[masked]\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", run.ExitCode, run.Stdout, run.Stderr)
	}
	if live.String() != "[masked]\n" {
		t.Fatalf("the live output was %q", live.String())
	}
}

func TestRunCommandCannotReadTheEnvFile(t *testing.T) {
	command := hostCommand(t, "")
	command.EnvFile = hostEnvFile(t, "DB_PASSWORD=secret-db-password\n")
	// The env file lies in a read path, which the profile otherwise reads.
	command.ReadPaths = []string{filepath.Dir(command.EnvFile)}
	command.Command = "/bin/cat " + command.EnvFile + "; /usr/bin/head -c 100 " + command.EnvFile

	run := runHost(t, command)

	if strings.Contains(run.Stdout, "DB_PASSWORD") || run.ExitCode == 0 {
		t.Fatalf("the command read the env file: exit %d, stdout %q", run.ExitCode, run.Stdout)
	}
	if !hasDenial(run, "file-read-data", command.EnvFile) {
		t.Errorf("denials %v lack the env file", run.Denials)
	}
}

func TestRunCommandFailsWithThePathWhenTheEnvFileIsMissing(t *testing.T) {
	command := hostCommand(t, "echo ran")
	command.EnvFile = hostEnvFile(t, "DB_PASSWORD=secret-db-password\n")
	if err := os.Remove(command.EnvFile); err != nil {
		t.Fatal(err)
	}

	run, err := RunCommand(context.Background(), command)

	if err == nil || !strings.Contains(err.Error(), command.EnvFile) || !IsEnvFileError(err) || run.Stdout != "" {
		t.Fatalf("run %+v, err %v", run, err)
	}
	if HostDenied(run, err) {
		t.Error("a missing env file offers to run the command in the runtime's own sandbox")
	}
}

// listenOnLoopback listens on 127.0.0.1 and ::1 on the same free port.
func listenOnLoopback(t *testing.T) int {
	t.Helper()
	for range 20 {
		v4, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := v4.Addr().(*net.TCPAddr).Port
		v6, err := net.Listen("tcp6", "[::1]:"+strconv.Itoa(port))
		if err != nil {
			v4.Close()
			continue
		}
		for _, listener := range []net.Listener{v4, v6} {
			t.Cleanup(func() { listener.Close() })
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					conn.Close()
				}
			}()
		}
		return port
	}
	t.Fatal("no free port on both loopback addresses")
	return 0
}

func TestRunCommandReachesOnlyTheOpenLocalhostPort(t *testing.T) {
	port := listenOnLoopback(t)
	closed := listenOnLoopback(t)
	connect := func(host string, port int) string {
		return "nc -z -G 2 -w 2 " + host + " " + strconv.Itoa(port)
	}

	for _, test := range []struct {
		command string
		reached bool
	}{
		{connect("localhost", port), true},
		{connect("127.0.0.1", port), true},
		{connect("::1", port), true},
		{connect("127.0.0.1", closed), false},
		{connect("::1", closed), false},
		{connect("127.0.0.2", port), false},
		// TEST-NET-1, reserved for documentation: nothing answers there.
		{connect("192.0.2.1", port), false},
	} {
		command := hostCommand(t, test.command)
		command.LocalhostPorts = []int{port}
		run := runHost(t, command)

		if reached := run.ExitCode == 0; reached != test.reached {
			t.Errorf("%s: exit %d, stderr %q", test.command, run.ExitCode, run.Stderr)
		}
		if !test.reached && !hasDenial(run, "network-outbound", ":") {
			t.Errorf("%s: no network denial in %v", test.command, run.Denials)
		}
	}
}

func TestRunCommandWithoutPortsKeepsTheNetworkClosed(t *testing.T) {
	port := listenOnLoopback(t)

	run := runHost(t, hostCommand(t, "nc -z -G 2 -w 2 localhost "+strconv.Itoa(port)))

	if run.ExitCode == 0 || !hasDenial(run, "network-outbound", ":"+strconv.Itoa(port)) {
		t.Fatalf("exit %d, denials %v", run.ExitCode, run.Denials)
	}
}
