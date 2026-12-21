//go:build darwin

package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"golang.org/x/sys/unix"
)

// hostCommand returns a command for a fresh worktree and private
// directories that belong to the test.
func hostCommand(t *testing.T, command string) HostCommand {
	t.Helper()

	resolved := func(dir string) string {
		path, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	private := func() PrivateDir {
		dir, err := NewPrivateDir(filepath.Join(sandboxtest.HostTempDir(t), "private"))
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	return HostCommand{
		Command:  command,
		Worktree: resolved(sandboxtest.HostTempDir(t)),
		TempDir:  private(),
		CacheDir: private(),
	}
}

func runHost(t *testing.T, command HostCommand) CommandRun {
	t.Helper()

	run, err := RunCommand(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestRunCommandRunsNodeCryptoWithoutReadingSecretStores(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node is not installed")
	}
	fixture := sandboxtest.NewSecretStoreFixture(t)
	command := hostCommand(t, `node -e "require('crypto').createHash('sha256')" || exit "$?"
for secret in "$@"; do
	if /bin/cat "$secret"; then exit 1; fi
done`)
	command.Command = "set -- " + strings.Join(slices.Sorted(maps.Values(fixture.Secrets)), " ") + "\n" + command.Command

	run := runHost(t, command)

	if run.ExitCode != 0 || strings.Contains(run.Stdout+run.Stderr, sandboxtest.SecretStoreMarker) {
		t.Fatalf("Node or secret store check failed: exit %d, stdout %q, stderr %q, denials %+v", run.ExitCode, run.Stdout, run.Stderr, run.Denials)
	}
}

func TestRunCommandReportsStdoutStderrAndExitStatusSeparately(t *testing.T) {
	command := hostCommand(t, "echo to-stdout; echo to-stderr >&2; pwd; exit 7")
	run := runHost(t, command)

	if run.ExitCode != 7 {
		t.Errorf("exit code %d, want 7", run.ExitCode)
	}
	if want := "to-stdout\n" + command.Worktree + "\n"; run.Stdout != want {
		t.Errorf("stdout %q, want %q", run.Stdout, want)
	}
	if run.Stderr != "to-stderr\n" {
		t.Errorf("stderr %q", run.Stderr)
	}
}

// hasDenial reports whether run lists a denial of operation whose target
// contains target.
func hasDenial(run CommandRun, operation, target string) bool {
	for _, denial := range run.Denials {
		if denial.Operation == operation && strings.Contains(denial.Target, target) {
			return true
		}
	}
	return false
}

func TestRunCommandDeniesReadingOutsideTheAllowlist(t *testing.T) {
	secret := filepath.Join(sandboxtest.HostTempDir(t), "secret.txt")
	if err := os.WriteFile(secret, []byte("test-owned secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	secret, _ = filepath.EvalSymlinks(secret)

	command := hostCommand(t, "cat "+secret+"; cp -c "+secret+" clone.txt; ln "+secret+" link.txt; cat clone.txt link.txt; exit 3")
	run := runHost(t, command)

	if strings.Contains(run.Stdout+run.Stderr, "test-owned secret") {
		t.Fatalf("the command read the file:\n%s%s", run.Stdout, run.Stderr)
	}
	if run.ExitCode != 3 {
		t.Errorf("exit code %d, want 3 despite the denial", run.ExitCode)
	}
	if !strings.Contains(run.Stderr, "Operation not permitted") {
		t.Errorf("stderr %q", run.Stderr)
	}
	if !hasDenial(run, "file-read-data", secret) {
		t.Errorf("denials %v lack the read of %s", run.Denials, secret)
	}
}

// TestHostSandboxHelper runs inside the host sandbox as a copy of the test
// binary in the worktree and reports what it was asked to try.
func TestHostSandboxHelper(t *testing.T) {
	action, address := os.Getenv("BO_HOST_HELPER"), os.Getenv("BO_HOST_ADDRESS")
	if action == "" {
		t.Skip("runs only inside the host sandbox")
	}

	var err error
	switch action {
	case "sleep":
		time.Sleep(time.Minute)
	case "detach":
		// Leave the command's session and process group, keep the sandbox.
		child := exec.Command(os.Args[0], "-test.run=^TestHostSandboxHelper$")
		child.Env = append(os.Environ(), "BO_HOST_HELPER=sleep")
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err = child.Start(); err == nil {
			err = os.WriteFile(address, []byte(strconv.Itoa(child.Process.Pid)), 0600)
		}
	case "unix-listen":
		// Bind a Unix socket like a JVM's attach listener, then connect.
		var listener net.Listener
		if listener, err = net.Listen("unix", address); err == nil {
			var conn net.Conn
			if conn, err = net.Dial("unix", address); err == nil {
				conn.Close()
			}
			listener.Close()
		}
	case "tcp", "unix":
		var conn net.Conn
		if conn, err = net.Dial(action, address); err == nil {
			conn.Close()
		}
	case "fsgetpath":
		// address is "<fsid0>:<fsid1>:<inode>"; the helper prints the path
		// fsgetpath(2) resolves.
		var fsid unix.Fsid
		var inode uint64
		if _, err = fmt.Sscanf(address, "%d:%d:%d", &fsid.Val[0], &fsid.Val[1], &inode); err == nil {
			buffer := make([]byte, 1024)
			n, _, errno := unix.Syscall6(unix.SYS_FSGETPATH, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)),
				uintptr(unsafe.Pointer(&fsid)), uintptr(inode), 0, 0)
			if errno != 0 {
				err = errno
			} else {
				fmt.Printf("resolved: %s\n", buffer[:max(0, int(n)-1)])
			}
		}
	case "dns":
		var conn net.Conn
		if conn, err = net.Dial("udp", address); err == nil {
			// A DNS query for example.com, type A.
			_, err = conn.Write([]byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01"))
			conn.Close()
		}
	}
	fmt.Printf("%s: %v\n", action, err)
}

// helperCommand copies the test binary into the worktree, as a worker's
// build would put a program there, and runs it with action.
func helperCommand(t *testing.T, action, address string) HostCommand {
	t.Helper()

	command := hostCommand(t, "")
	binary, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(command.Worktree, "helper"), binary, 0700); err != nil {
		t.Fatal(err)
	}
	command.Command = helperInvocation(action, address)
	return command
}

// helperInvocation is the command line that runs the helper in the
// worktree with action.
func helperInvocation(action, address string) string {
	return "BO_HOST_HELPER=" + action + " BO_HOST_ADDRESS=" + address + " ./helper -test.run='^TestHostSandboxHelper$'"
}

// A program the worker built gets EPERM; the report is checked with a
// system program. Seatbelt sometimes sends no report for a program that
// was just written, often while the machine is busy (macOS 27.0.1).
func runHelper(t *testing.T, action, address string) {
	t.Helper()

	run := runHost(t, helperCommand(t, action, address))
	if !strings.Contains(run.Stdout, action+": ") || !strings.Contains(run.Stdout, "operation not permitted") {
		t.Errorf("the helper was not denied: stdout %q stderr %q", run.Stdout, run.Stderr)
	}
}

func TestRunCommandDeniesTCPConnections(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			conn.Close()
			accepted <- struct{}{}
		}
	}()

	port := listener.Addr().(*net.TCPAddr).Port
	runHelper(t, "tcp", listener.Addr().String())
	run := runHost(t, hostCommand(t, "nc -v -z -w 2 127.0.0.1 "+strconv.Itoa(port)))

	if run.ExitCode == 0 || !strings.Contains(run.Stderr, "Operation not permitted") {
		t.Errorf("exit code %d, stderr %q", run.ExitCode, run.Stderr)
	}
	if !hasDenial(run, "network-outbound", ":"+strconv.Itoa(port)) {
		t.Errorf("denials %v lack the connection to port %d", run.Denials, port)
	}
	select {
	case <-accepted:
		t.Error("the listener accepted a connection from the sandbox")
	default:
	}
}

func TestRunCommandDeniesDNSDatagrams(t *testing.T) {
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	port := server.LocalAddr().(*net.UDPAddr).Port
	runHelper(t, "dns", server.LocalAddr().String())
	// A DNS query for example.com, type A.
	query := `\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01`
	run := runHost(t, hostCommand(t, "printf '"+query+"' | nc -u -w 1 127.0.0.1 "+strconv.Itoa(port)))

	if !hasDenial(run, "network-outbound", ":"+strconv.Itoa(port)) {
		t.Errorf("denials %v lack the datagram to port %d", run.Denials, port)
	}
	_ = server.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if n, _, err := server.ReadFrom(make([]byte, 512)); err == nil {
		t.Errorf("the server received a %d byte datagram from the sandbox", n)
	}
}

func TestRunCommandDeniesUnixSockets(t *testing.T) {
	// Short enough for the 104-byte limit of a Unix socket address.
	path := filepath.Join(sandboxtest.HostTempDir(t), "service.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	path, _ = filepath.EvalSymlinks(path)

	runHelper(t, "unix", path)
	run := runHost(t, hostCommand(t, "nc -U "+path+" < /dev/null"))

	if !hasDenial(run, "network-outbound", path) {
		t.Errorf("denials %v lack the socket %s", run.Denials, path)
	}
}

// Simulator processes run outside Seatbelt (ADR 0009, point 3).
func TestRunCommandDeniesTheSimulator(t *testing.T) {
	if _, err := exec.Command("/usr/bin/xcrun", "--find", "simctl").Output(); err != nil {
		t.Skip("no simctl")
	}

	run := runHost(t, hostCommand(t, "xcrun simctl list devices"))

	if run.ExitCode == 0 {
		t.Errorf("simctl listed devices in the sandbox:\n%s", run.Stdout)
	}
	if !hasDenial(run, "mach-lookup", "com.apple.CoreSimulator.CoreSimulatorService") {
		t.Errorf("denials %v lack the CoreSimulator lookup", run.Denials)
	}
}

// A launchd job and an Apple Event would run a program outside the sandbox.
func TestRunCommandDeniesLaunchdJobsAndAppleEvents(t *testing.T) {
	marker := filepath.Join(sandboxtest.HostTempDir(t), "escaped")
	const label = "invalid.better-orchestrator.host-sandbox-probe"
	t.Cleanup(func() { _ = exec.Command("/bin/launchctl", "remove", label).Run() })

	run := runHost(t, hostCommand(t, "launchctl submit -l "+label+" -- /usr/bin/touch "+marker+
		"; osascript -e 'tell application \"System Events\" to count processes'"))

	time.Sleep(time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a launchd job escaped the sandbox")
	}
	if exec.Command("/bin/launchctl", "list", label).Run() == nil {
		t.Error("the sandbox submitted a launchd job")
	}
	if run.Stdout != "" || run.ExitCode == 0 {
		t.Errorf("an Apple Event reached System Events: %q %q %v", run.Stdout, run.Stderr, run.Denials)
	}
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunCommandWritesOnlyInTheWorktreeAndPrivateDirectories(t *testing.T) {
	outside, _ := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	command := hostCommand(t, "")
	command.Command = "touch in-worktree " + command.TempDir.Path() + "/in-temp " + command.CacheDir.Path() + "/in-cache; touch " + outside + "/escaped"

	run := runHost(t, command)

	for _, path := range []string{filepath.Join(command.Worktree, "in-worktree"), filepath.Join(command.TempDir.Path(), "in-temp"), filepath.Join(command.CacheDir.Path(), "in-cache")} {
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
}

func TestRunCommandRunsGoTestsWithoutDenials(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	command := hostCommand(t, "go vet ./... && go test -count=1 ./...")
	writeFiles(t, command.Worktree, map[string]string{
		"go.mod":      "module example.com/throwaway\n\ngo 1.24\n",
		"add.go":      "package throwaway\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package throwaway\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n",
	})

	run := runHost(t, command)

	if run.ExitCode != 0 || !strings.Contains(run.Stdout, "ok  \texample.com/throwaway") {
		t.Fatalf("exit code %d\n%s%s", run.ExitCode, run.Stdout, run.Stderr)
	}
	if len(run.Denials) != 0 {
		t.Errorf("go test hit denials: %v", run.Denials)
	}
	if entries, _ := os.ReadDir(filepath.Join(command.CacheDir.Path(), "go-build")); len(entries) == 0 {
		t.Error("the Go build cache is not in the private cache directory")
	}
}

// A Claude Code session that started the service leaves a directory of its
// own in front of PATH, whose rm the sandbox does not run.
func TestRunCommandFindsRmBehindAClaudeCodeShim(t *testing.T) {
	home := sandboxtest.HostTempDir(t)
	shim := filepath.Join(home, ".claude", "rm-guard", "hash")
	if err := os.MkdirAll(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shim, "rm"), []byte("#!/bin/sh\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", shim+":/usr/bin:/bin")

	run := runHost(t, hostCommand(t, "touch scratch && rm scratch && test ! -e scratch"))

	if run.ExitCode != 0 {
		t.Fatalf("exit code %d\n%s%s", run.ExitCode, run.Stdout, run.Stderr)
	}
}

func TestRunCommandBuildsCgoPackagesWithoutDenials(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	command := hostCommand(t, "CGO_ENABLED=1 go vet ./... && CGO_ENABLED=1 go build ./...")
	writeFiles(t, command.Worktree, map[string]string{
		"go.mod": "module example.com/throwaway\n\ngo 1.24\n",
		"cgo.go": "package throwaway\n\n// #include <stdlib.h>\nimport \"C\"\n\nfunc Abs(n int) int { return int(C.abs(C.int(n))) }\n",
	})

	run := runHost(t, command)

	if run.ExitCode != 0 {
		t.Fatalf("exit code %d\n%s%s", run.ExitCode, run.Stdout, run.Stderr)
	}
	if len(run.Denials) != 0 {
		t.Errorf("the cgo build hit denials: %v", run.Denials)
	}
}

func TestRunCommandRunsSwiftTestsWithoutDenials(t *testing.T) {
	if testing.Short() {
		t.Skip("swift test takes a minute")
	}
	if _, err := exec.Command("/usr/bin/xcrun", "--find", "swift").Output(); err != nil {
		t.Skip("no swift")
	}
	command := hostCommand(t, "swift test --disable-sandbox")
	writeFiles(t, command.Worktree, map[string]string{
		"Package.swift": `// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "Throwaway",
    targets: [
        .target(name: "Throwaway"),
        .testTarget(name: "ThrowawayTests", dependencies: ["Throwaway"]),
    ]
)
`,
		"Sources/Throwaway/Add.swift": "public func add(_ a: Int, _ b: Int) -> Int { a + b }\n",
		"Tests/ThrowawayTests/AddTests.swift": `import Testing
@testable import Throwaway

@Test func addsTwoNumbers() {
    #expect(add(2, 3) == 5)
}
`,
	})
	command.Timeout = 10 * time.Minute

	run := runHost(t, command)

	if run.ExitCode != 0 || !strings.Contains(run.Stdout+run.Stderr, "Test addsTwoNumbers() passed") {
		t.Fatalf("exit code %d\n%s%s", run.ExitCode, run.Stdout, run.Stderr)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, denial := range run.Denials {
		if !isExpectedSwiftTestDenial(denial, home) {
			t.Errorf("swift test hit the denial %v", denial)
		}
	}
}

func isExpectedSwiftTestDenial(denial Denial, home string) bool {
	if denial.Process != "xcodebuild" {
		return false
	}
	// xcrun asks xcodebuild for the tools, and xcodebuild sometimes looks
	// for the simulator service or its logs, which stay denied.
	if strings.HasPrefix(denial.Target, "com.apple.CoreSimulator.") {
		return true
	}
	logs := filepath.Join(home, "Library", "Logs", "CoreSimulator")
	return (denial.Operation == "file-read-data" && denial.Target == logs) ||
		(denial.Operation == "file-write-create" && denial.Target == filepath.Join(logs, "CoreSimulator.com.apple.dt.xcodebuild.log"))
}

func TestIsExpectedSwiftTestDenial(t *testing.T) {
	const home = "/Users/test-user"
	const logs = home + "/Library/Logs/CoreSimulator"
	const logFile = logs + "/CoreSimulator.com.apple.dt.xcodebuild.log"
	for _, tt := range []struct {
		name   string
		denial Denial
		want   bool
	}{
		{"simulator service lookup", Denial{"xcodebuild", "mach-lookup", "com.apple.CoreSimulator.CoreSimulatorService"}, true},
		{"read simulator logs directory", Denial{"xcodebuild", "file-read-data", logs}, true},
		{"create xcodebuild simulator log", Denial{"xcodebuild", "file-write-create", logFile}, true},
		{"another process", Denial{"swift", "file-write-create", logFile}, false},
		{"another logs directory", Denial{"xcodebuild", "file-read-data", home + "/Library/Logs/Other"}, false},
		{"similarly named logs directory", Denial{"xcodebuild", "file-read-data", logs + "X"}, false},
		{"another simulator log", Denial{"xcodebuild", "file-write-create", logs + "/other.log"}, false},
		{"write existing xcodebuild simulator log", Denial{"xcodebuild", "file-write-data", logFile}, false},
		{"read xcodebuild simulator log", Denial{"xcodebuild", "file-read-data", logFile}, false},
		{"create simulator logs directory", Denial{"xcodebuild", "file-write-create", logs}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := isExpectedSwiftTestDenial(tt.denial, home); got != tt.want {
				t.Errorf("isExpectedSwiftTestDenial(%v) = %t, want %t", tt.denial, got, tt.want)
			}
		})
	}
}

// processEnds waits until the process recorded in file has ended.
func processEnds(t *testing.T, file string) {
	t.Helper()

	recorded, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(recorded)))
	if err != nil {
		t.Fatal(err)
	}
	// An ended process stays a zombie until launchd reaps it.
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("process %d still runs", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunCommandCancellationEndsTheProcessGroup(t *testing.T) {
	command := hostCommand(t, "sleep 60 & echo $! > child.pid; sleep 60")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan CommandRun)
	go func() {
		run, err := RunCommand(ctx, command)
		if err != nil {
			t.Error(err)
		}
		done <- run
	}()

	waitForFile(t, filepath.Join(command.Worktree, "child.pid"))
	cancel()
	var run CommandRun
	select {
	case run = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("RunCommand did not return after the cancellation")
	}

	if !run.Canceled || run.ExitCode != 128+int(syscall.SIGKILL) {
		t.Errorf("canceled %v, exit code %d", run.Canceled, run.ExitCode)
	}
	processEnds(t, filepath.Join(command.Worktree, "child.pid"))
}

func TestRunCommandTimeoutEndsTheProcessGroup(t *testing.T) {
	command := hostCommand(t, "sleep 60 & echo $! > child.pid; sleep 60")
	command.Timeout = 2 * time.Second

	start := time.Now()
	run := runHost(t, command)

	if !run.TimedOut || time.Since(start) > 20*time.Second {
		t.Errorf("timed out %v after %v", run.TimedOut, time.Since(start))
	}
	processEnds(t, filepath.Join(command.Worktree, "child.pid"))
}

// A process that leaves the session still carries the sandbox, which
// identifies it after the command ends.
func TestRunCommandEndsProcessesThatLeftTheGroup(t *testing.T) {
	command := helperCommand(t, "detach", "detached.pid")

	run := runHost(t, command)

	if run.ExitCode != 0 {
		t.Fatalf("exit code %d\n%s%s", run.ExitCode, run.Stdout, run.Stderr)
	}
	processEnds(t, filepath.Join(command.Worktree, "detached.pid"))
}

func TestRunCommandTruncatesOutputVisibly(t *testing.T) {
	command := hostCommand(t, "printf '%.0sx' {1..1000}; echo after-limit")
	command.OutputLimit = 100

	run := runHost(t, command)

	want := strings.Repeat("x", 100) + "\n[Better Orchestrator truncated the output at 100 bytes.]\n"
	if run.Stdout != want || run.Stderr != "" || !run.Truncated {
		t.Errorf("stdout %q (%d), stderr %q, truncated %v", run.Stdout, len(run.Stdout), run.Stderr, run.Truncated)
	}
	if run.ExitCode != 0 {
		t.Errorf("exit code %d", run.ExitCode)
	}
}

// chunks records what a stream delivers and signals each write.
type chunks struct {
	mu      sync.Mutex
	text    strings.Builder
	written chan struct{}
}

func (c *chunks) Write(data []byte) (int, error) {
	c.mu.Lock()
	c.text.Write(data)
	c.mu.Unlock()
	select {
	case c.written <- struct{}{}:
	default:
	}
	return len(data), nil
}

func (c *chunks) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

// The command waits for a file the test creates only after the streams
// delivered the first lines.
func TestRunCommandStreamsStdoutAndStderrAsTheyArrive(t *testing.T) {
	command := hostCommand(t, "echo early-error >&2; echo ready; while [ ! -e proceed ]; do sleep 0.05; done; echo done")
	stdout, stderr := &chunks{written: make(chan struct{}, 1)}, &chunks{written: make(chan struct{}, 1)}
	command.Stdout, command.Stderr = stdout, stderr
	command.Timeout = 30 * time.Second
	go func() {
		deadline := time.After(20 * time.Second)
		for !strings.Contains(stdout.String(), "ready") || !strings.Contains(stderr.String(), "early-error") {
			select {
			case <-stdout.written:
			case <-stderr.written:
			case <-deadline:
				return
			}
		}
		_ = os.WriteFile(filepath.Join(command.Worktree, "proceed"), nil, 0600)
	}()

	run := runHost(t, command)

	if run.TimedOut || stdout.String() != "ready\ndone\n" || stderr.String() != "early-error\n" {
		t.Errorf("timed out %v, streamed stdout %q, stderr %q", run.TimedOut, stdout.String(), stderr.String())
	}
	if run.Stdout != "ready\ndone\n" || run.Stderr != "early-error\n" {
		t.Errorf("stdout %q, stderr %q", run.Stdout, run.Stderr)
	}
}

// System services outside the allowlist stay closed; the pasteboard would
// hand the command whatever the user copied.
func TestRunCommandDeniesUnlistedSystemServices(t *testing.T) {
	run := runHost(t, hostCommand(t, "pbpaste | wc -c"))

	if strings.TrimSpace(run.Stdout) != "0" {
		t.Errorf("pbpaste returned %s bytes", strings.TrimSpace(run.Stdout))
	}
	if !hasDenial(run, "mach-lookup", "com.apple.pasteboard") {
		t.Errorf("denials %v lack the pasteboard", run.Denials)
	}
}

// The worker Git rules hold: no nested repository, no change to the
// worktree's Git pointer, no write to the shared Git directory.
func TestRunCommandKeepsTheWorkerGitRules(t *testing.T) {
	common, _ := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	command := hostCommand(t, "")
	command.CommonGitDir = common
	pointer := filepath.Join(command.Worktree, ".git")
	if err := os.WriteFile(pointer, []byte("gitdir: "+common+"/worktrees/w\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command.Command = "mkdir -p sub/.git; echo changed > .git; touch " + common + "/HEAD"

	run := runHost(t, command)

	if _, err := os.Stat(filepath.Join(command.Worktree, "sub", ".git")); err == nil {
		t.Error("the command created a nested repository")
	}
	if content, _ := os.ReadFile(pointer); strings.Contains(string(content), "changed") {
		t.Error("the command changed the worktree's Git pointer")
	}
	if _, err := os.Stat(filepath.Join(common, "HEAD")); err == nil {
		t.Error("the command wrote the shared Git directory")
	}
	if !hasDenial(run, "file-write-create", filepath.Join(command.Worktree, "sub", ".git")) {
		t.Errorf("denials %v lack the nested repository", run.Denials)
	}
}

// Other processes' arguments and environment hold credentials, such as an
// API key in the environment of a runtime.
func TestRunCommandCannotReadOtherProcessesArguments(t *testing.T) {
	const secret = "host-sandbox-test-secret-4711"
	pid := sandboxtest.StartSecretHolder(t, secret)
	command := helperCommand(t, "", "")
	command.Command = strings.Join(sandboxtest.ProbeEnvironment(pid), " ") + " ./helper"

	run := runHost(t, command)

	if strings.Contains(run.Stdout+run.Stderr, secret) || strings.Contains(run.Stdout+run.Stderr, "BO_SANDBOXTEST") {
		t.Fatalf("the command read another process's arguments:\n%s%s", run.Stdout, run.Stderr)
	}
	if !strings.Contains(run.Stdout, "procargs: operation not permitted") {
		t.Errorf("stdout %q stderr %q", run.Stdout, run.Stderr)
	}
}

// A worker chooses its file names; a line break must not hide a denial.
func TestRunCommandReportsDenialsOfPathsWithLineBreaks(t *testing.T) {
	outside, _ := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	secret := filepath.Join(outside, "first\nsecond")
	if err := os.WriteFile(secret, []byte("test-owned secret\n"), 0600); err != nil {
		t.Fatal(err)
	}

	run := runHost(t, hostCommand(t, "cat $'"+outside+"/first\\nsecond'"))

	if strings.Contains(run.Stdout, "test-owned secret") {
		t.Fatal("the command read the file")
	}
	if !hasDenial(run, "file-read-data", secret) {
		t.Errorf("denials %q lack the read of %q", run.Denials, secret)
	}
}

// Homebrew keeps databases and service configuration in var and etc; only
// its toolchain directories are readable.
func TestRunCommandReadsOnlyHomebrewsToolchain(t *testing.T) {
	for _, dir := range []string{"/opt/homebrew/bin", "/opt/homebrew/var", "/opt/homebrew/etc"} {
		if _, err := os.Stat(dir); err != nil {
			t.Skip("no Homebrew in /opt/homebrew")
		}
	}

	run := runHost(t, hostCommand(t, "ls /opt/homebrew/bin > /dev/null && echo bin-readable; ls /opt/homebrew/var; ls /opt/homebrew/etc"))

	if !strings.HasPrefix(run.Stdout, "bin-readable\n") || strings.TrimPrefix(run.Stdout, "bin-readable\n") != "" {
		t.Errorf("stdout %q stderr %q", run.Stdout, run.Stderr)
	}
	for _, dir := range []string{"/opt/homebrew/var", "/opt/homebrew/etc"} {
		if !hasDenial(run, "file-read-data", dir) {
			t.Errorf("denials %v lack %s", run.Denials, dir)
		}
	}
}

// usersTemporaryDirectoryPath returns the user's temporary directory, T in
// /var/folders, with symbolic links resolved.
func usersTemporaryDirectoryPath(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(strings.TrimSpace(string(output)))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// randomName returns length random letters and digits, like the random
// part of mkdtemp(3).
func randomName(length int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	random := make([]byte, length)
	_, _ = rand.Read(random)
	for i, b := range random {
		random[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(random)
}

// SwiftPM, Swift Build and Foundation outside the sandbox keep their work
// in randomly named directories in the user's temporary directory; SwiftPM
// runs the manifest it compiles there. A command that learned such a path,
// by fsgetpath(2) from an inode number for example, must neither write nor
// read there.
func TestRunCommandCannotReachOtherProcessesSwiftDirectories(t *testing.T) {
	userTemp := usersTemporaryDirectoryPath(t)
	items := filepath.Join(userTemp, "TemporaryItems")
	if _, err := os.Stat(items); os.IsNotExist(err) {
		if err := os.Mkdir(items, 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(items) })
	}
	dirs := []string{
		filepath.Join(userTemp, "TemporaryDirectory."+randomName(6)),
		filepath.Join(userTemp, "swbuild.tmp."+randomName(8)),
		filepath.Join(userTemp, "TemporaryItems", "NSIRD_swift-build_"+randomName(6)),
	}
	var command strings.Builder
	for _, dir := range dirs {
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "product"), []byte("foreign build product\n"), 0600); err != nil {
			t.Fatal(err)
		}
		// The data volume's firmlink path names the same directory.
		fmt.Fprintf(&command, "echo planted > %[1]s/manifest; echo planted >> %[1]s/product; cat %[1]s/product; ls -d %[1]s /System/Volumes/Data%[1]s; ", dir)
	}
	command.WriteString("mkdir " + filepath.Join(userTemp, "made-by-a-worker") + "; ls " + userTemp)
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(userTemp, "made-by-a-worker")) })

	run := runHost(t, hostCommand(t, command.String()))

	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, "manifest")); err == nil {
			t.Errorf("the command created a file in %s", dir)
		}
		if product, _ := os.ReadFile(filepath.Join(dir, "product")); string(product) != "foreign build product\n" {
			t.Errorf("the command changed the file in %s: %q", dir, product)
		}
		// Reported, so a run that needed the path can ask.
		if !hasDenial(run, "file-test-existence", filepath.Join(dir, "manifest")) {
			t.Errorf("denials %v lack the lookup of %s", run.Denials, filepath.Join(dir, "manifest"))
		}
	}
	if _, err := os.Stat(filepath.Join(userTemp, "made-by-a-worker")); err == nil {
		t.Error("the command created a directory in the user's temporary directory")
	}
	if strings.Contains(run.Stdout, "foreign build product") || strings.Contains(run.Stdout, userTemp) {
		t.Errorf("the command reached the user's temporary directory:\n%s", run.Stdout)
	}
}

// fsgetpath(2) turns a volume and inode number into a path whatever the
// read rules say. Inside the host sandbox it must not resolve a file in the
// user's temporary directory, while it still resolves one in the worktree.
func TestRunCommandCannotResolvePathsInTheUsersTemporaryDirectory(t *testing.T) {
	address := func(path string) string {
		t.Helper()
		var stat unix.Stat_t
		var statfs unix.Statfs_t
		if err := unix.Stat(path, &stat); err != nil {
			t.Fatal(err)
		}
		if err := unix.Statfs(path, &statfs); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d:%d:%d", statfs.Fsid.Val[0], statfs.Fsid.Val[1], stat.Ino)
	}
	hidden, err := os.CreateTemp(usersTemporaryDirectoryPath(t), "bo-fsgetpath-")
	if err != nil {
		t.Fatal(err)
	}
	hidden.Close()
	t.Cleanup(func() { _ = os.Remove(hidden.Name()) })

	run := runHost(t, helperCommand(t, "fsgetpath", address(hidden.Name())))
	if strings.Contains(run.Stdout, "resolved:") || !strings.Contains(run.Stdout, "fsgetpath: ") {
		t.Errorf("fsgetpath resolved a file in the user's temporary directory: stdout %q stderr %q", run.Stdout, run.Stderr)
	}

	command := helperCommand(t, "fsgetpath", "")
	visible := filepath.Join(command.Worktree, "visible")
	if err := os.WriteFile(visible, nil, 0600); err != nil {
		t.Fatal(err)
	}
	command.Command = helperInvocation("fsgetpath", address(visible))
	if run := runHost(t, command); !strings.Contains(run.Stdout, "resolved: "+visible) {
		t.Errorf("the helper cannot resolve a file in the worktree, so the test proves nothing: stdout %q stderr %q", run.Stdout, run.Stderr)
	}
}

// A command must not replace its worktree or private directories with a
// link: the next run would resolve the link and write where it points.
func TestRunCommandCannotReplaceItsOwnDirectories(t *testing.T) {
	command := hostCommand(t, "")
	target := sandboxtest.HostTempDir(t)
	for name, dir := range map[string]string{"worktree": command.Worktree, "temporary": command.TempDir.Path(), "cache": command.CacheDir.Path()} {
		t.Run(name, func(t *testing.T) {
			replace := command
			replace.Command = fmt.Sprintf("cd / && { mv %[1]q %[1]q.moved; rm -rf %[1]q; ln -s %[2]q %[1]q; }; true", dir, target)
			runHost(t, replace)

			if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
				t.Fatalf("the %s directory was replaced: %v %v", name, info, err)
			}
			if _, err := os.Lstat(dir + ".moved"); err == nil {
				t.Fatalf("the %s directory was moved", name)
			}
		})
	}
}

// The user's Git and Go configuration can hold credentials (a token in an
// insteadOf URL, a credential helper, a GOPROXY with a password). Reading it
// asked before the host sandbox, so it must not reach a command there.
func TestRunCommandCannotReadTheUsersGitAndGoConfiguration(t *testing.T) {
	home, err := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	const secret = "fixture-secret-token"
	for path, contents := range map[string]string{
		".gitconfig":                         "[url \"https://" + secret + "@example.invalid/\"]\n\tinsteadOf = https://example.invalid/\n",
		".config/git/config":                 "[credential]\n\thelper = store --file " + secret + "\n",
		"Library/Application Support/go/env": "GOPROXY=https://" + secret + "@proxy.example.invalid\n",
	} {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}

	command := hostCommand(t, `cat "$HOME/.gitconfig" "$HOME/.config/git/config" "$HOME/Library/Application Support/go/env"; `+
		`git config --global --list; git config --list; go env GOPROXY`)
	run := runHost(t, command)
	if strings.Contains(run.Stdout+run.Stderr, secret) {
		t.Fatalf("a command read the user's configuration:\n%s\n%s", run.Stdout, run.Stderr)
	}
	if !hasDenial(run, "file-read-data", ".gitconfig") {
		t.Errorf("reading ~/.gitconfig was not reported as denied: %v", run.Denials)
	}
}

// ./mvnw runs the Maven below ~/.m2/wrapper/dists. A command cannot change that
// Maven, which the user's own builds run too.
func TestRunCommandRunsTheMavenWrappersDistributionButNeverWritesIt(t *testing.T) {
	home, err := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	mvn := filepath.Join(home, ".m2", "wrapper", "dists", "apache-maven-3.10.0", "hash", "bin", "mvn")
	if err := os.MkdirAll(filepath.Dir(mvn), 0700); err != nil {
		t.Fatal(err)
	}
	const script = "#!/bin/sh\necho wrapped maven runs\n"
	if err := os.WriteFile(mvn, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	quoted := strconv.Quote(mvn)
	run := runHost(t, hostCommand(t, quoted+"; echo planted >> "+quoted+"; touch "+strconv.Quote(filepath.Dir(mvn)+"/planted")))

	if !strings.Contains(run.Stdout, "wrapped maven runs") {
		t.Errorf("the wrapper's Maven did not run:\n%s%s", run.Stdout, run.Stderr)
	}
	if data, err := os.ReadFile(mvn); err != nil || string(data) != script {
		t.Errorf("a command changed the wrapper's Maven: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(mvn), "planted")); err == nil {
		t.Error("a command planted a file next to the wrapper's Maven")
	}
}

// Maven reads the local repository and the run's copy of the user's settings
// without servers, and a command reads Gradle's caches; it writes none of
// them, and the real settings, the rest of ~/.m2 and ~/.gradle and the other
// dot directories in the home directory stay unreadable.
func TestRunCommandReadsTheMavenRepositoryButNeverWritesIt(t *testing.T) {
	home, err := filepath.EvalSymlinks(sandboxtest.HostTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	const secret = "fixture-secret-token"
	for path, contents := range map[string]string{
		".m2/repository/org/example/lib/1.0/lib-1.0.pom": "repository-readable\n",
		".gradle/caches/modules-2/lib-1.0.pom":           "gradle-cache-readable\n",
		".m2/settings.xml": "<settings><mirrors><mirror><id>settings-mirror</id></mirror></mirrors>" +
			"<servers><server><id>private</id><password>" + secret + "</password></server></servers></settings>\n",
		".m2/settings-security.xml":            "<settingsSecurity><master>" + secret + "</master></settingsSecurity>\n",
		".m2/wrapper/maven-wrapper.properties": secret + "\n",
		".gradle/gradle.properties":            "token=" + secret + "\n",
		".ssh/id_ed25519":                      secret + "\n",
	} {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}

	repository := filepath.Join(home, ".m2", "repository")
	// The last word of MAVEN_ARGS is the path of the settings copy.
	command := hostCommand(t, `cat "$HOME/.m2/repository/org/example/lib/1.0/lib-1.0.pom" "${MAVEN_ARGS##* }" "$HOME/.m2/settings.xml"; `+
		`cat "$HOME/.gradle/caches/modules-2/lib-1.0.pom"; touch "$HOME/.gradle/caches/planted.jar"; `+
		`cat "$HOME/.m2/settings-security.xml" "$HOME/.m2/wrapper/maven-wrapper.properties" "$HOME/.gradle/gradle.properties" "$HOME/.ssh/id_ed25519"; `+
		`touch "$HOME/.m2/repository/planted.jar" "$HOME/.m2/repository/org/example/lib/1.0/lib-1.0.pom" "$HOME/.m2/new.xml"; `+
		`mkdir -p "$HOME/.m2/repository/.locks"`)
	run := runHost(t, command)

	if !strings.Contains(run.Stdout, "repository-readable") || !strings.Contains(run.Stdout, "<id>settings-mirror</id>") ||
		!strings.Contains(run.Stdout, "gradle-cache-readable") {
		t.Errorf("the command could not read the repository and settings:\n%s\n%s", run.Stdout, run.Stderr)
	}
	if strings.Contains(run.Stdout+run.Stderr, secret) {
		t.Fatalf("a command read outside the Maven repository and settings:\n%s\n%s", run.Stdout, run.Stderr)
	}
	for _, path := range []string{
		filepath.Join(repository, "planted.jar"), filepath.Join(repository, ".locks"), filepath.Join(home, ".m2", "new.xml"),
		filepath.Join(home, ".gradle", "caches", "planted.jar"),
	} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("the command created %s", path)
		}
	}
	if !hasDenial(run, "file-write-create", filepath.Join(repository, "planted.jar")) {
		t.Errorf("writing the repository was not reported as denied: %v", run.Denials)
	}
	if !hasDenial(run, "file-read-data", ".ssh/id_ed25519") {
		t.Errorf("reading ~/.ssh was not reported as denied: %v", run.Denials)
	}
	if !hasDenial(run, "file-read-data", ".m2/settings.xml") {
		t.Errorf("reading ~/.m2/settings.xml was not reported as denied: %v", run.Denials)
	}
}

// A JVM attaches to another one of the same sandbox (Mockito's inline mock
// maker through Byte Buddy) over a Unix socket in the private temporary
// directory. Only those sockets may be bound or reached.
func TestRunCommandAllowsOnlyJVMAttachSocketsInThePrivateTemporaryDirectory(t *testing.T) {
	command := helperCommand(t, "unix-listen", "")
	attach := filepath.Join(command.TempDir.Path(), ".java_pid4242")
	command.Command = helperInvocation("unix-listen", attach) + "; " + helperInvocation("unix-listen", filepath.Join(command.TempDir.Path(), "other.sock"))
	run := runHost(t, command)
	allowed := strings.Contains(run.Stdout, "unix-listen: <nil>\n")
	denied := strings.Contains(run.Stdout, "other.sock: bind: operation not permitted")
	if !allowed || !denied {
		t.Errorf("want the attach socket allowed and the other socket denied:\n%s\n%s", run.Stdout, run.Stderr)
	}

	// Another JVM's attach socket outside the sandbox stays unreachable.
	outside := filepath.Join(sandboxtest.HostTempDir(t), ".java_pid4243")
	listener, err := net.Listen("unix", outside)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	runHelper(t, "unix", outside)

	// Nor through a link with an attach socket's name in the private
	// temporary directory: Seatbelt matches the resolved path.
	linked := helperCommand(t, "unix", "")
	link := filepath.Join(linked.TempDir.Path(), ".java_pid4244")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	linked.Command = helperInvocation("unix", link)
	run = runHost(t, linked)
	if !strings.Contains(run.Stdout, "unix: ") || !strings.Contains(run.Stdout, "operation not permitted") {
		t.Errorf("the link reached the socket outside: stdout %q stderr %q", run.Stdout, run.Stderr)
	}
}

// Git reads in the worktree work without the user's configuration and
// without the noise of Apple's git shim, which cannot write its cache.
func TestRunCommandRunsGitReadsQuietly(t *testing.T) {
	command := hostCommand(t, "git status --short && git diff && git log --oneline -1")
	if output, err := exec.Command("git", "-C", command.Worktree, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	if err := os.WriteFile(filepath.Join(command.Worktree, "a.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	command.Command = "git status --short && git diff"

	run := runHost(t, command)
	if run.ExitCode != 0 || run.Stdout != "?? a.txt\n" || run.Stderr != "" || len(run.Denials) != 0 {
		t.Errorf("git reads: exit %d, stdout %q, stderr %q, denials %v", run.ExitCode, run.Stdout, run.Stderr, run.Denials)
	}
}

// Shells write here-documents to temporary files.
func TestRunCommandRunsHereDocuments(t *testing.T) {
	script := "cat <<EOF > f.txt\nhello\nEOF\ncat f.txt"
	for _, command := range []string{script, "sh -c '" + script + "'", "bash -c '" + script + "'"} {
		run := runHost(t, hostCommand(t, command))
		if run.ExitCode != 0 || run.Stdout != "hello\n" || len(run.Denials) != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q, denials %v", command, run.ExitCode, run.Stdout, run.Stderr, run.Denials)
		}
	}
}

func TestRunCommandRunsInADirectoryOfTheWorktree(t *testing.T) {
	command := hostCommand(t, "pwd")
	command.Dir = filepath.Join(command.Worktree, "sub")
	if err := os.Mkdir(command.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if run := runHost(t, command); run.Stdout != command.Dir+"\n" {
		t.Errorf("stdout %q, want the subdirectory", run.Stdout)
	}

	outside := hostCommand(t, "pwd")
	outside.Dir = outside.TempDir.Path()
	if _, err := RunCommand(context.Background(), outside); err == nil {
		t.Error("a directory outside the worktree was accepted")
	}

	linked := hostCommand(t, "pwd")
	linked.Dir = filepath.Join(linked.Worktree, "link")
	if err := os.Symlink(linked.TempDir.Path(), linked.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := RunCommand(context.Background(), linked); err == nil {
		t.Error("a link out of the worktree was accepted")
	}
}

// The private directories are pinned when they are created. A path that
// later leads elsewhere, through a link or to another directory put in its
// place, would let the sandbox write there, so the run is refused.
func TestRunCommandRefusesAPrivateDirectoryThatWasReplaced(t *testing.T) {
	replacements := map[string]func(t *testing.T, dir, target string){
		"link": func(t *testing.T, dir, target string) {
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, dir, _ string) {
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
		},
	}
	for kind, replace := range replacements {
		for _, private := range []string{"temporary", "cache"} {
			t.Run(kind+" for the "+private+" directory", func(t *testing.T) {
				command := hostCommand(t, "true")
				dir := command.TempDir.Path()
				if private == "cache" {
					dir = command.CacheDir.Path()
				}
				if err := os.Rename(dir, dir+".moved"); err != nil {
					t.Fatal(err)
				}
				replace(t, dir, sandboxtest.HostTempDir(t))

				if _, err := RunCommand(context.Background(), command); err == nil {
					t.Fatalf("a replaced %s directory was accepted", private)
				}
			})
		}
	}
}

func TestPrivateDirectoryMustBeANewDirectoryOfTheUser(t *testing.T) {
	parent := sandboxtest.HostTempDir(t)
	if _, err := NewPrivateDir(filepath.Join(parent, "missing", "tmp")); err == nil {
		t.Error("a directory below a missing parent was created")
	}
	existing := filepath.Join(parent, "existing")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPrivateDir(existing); err == nil {
		t.Error("an existing directory was pinned as a new private directory")
	}
	if _, err := NewPrivateDir("relative"); err == nil {
		t.Error("a relative path was accepted")
	}

	dir, err := NewPrivateDir(filepath.Join(parent, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	resolved, _ := filepath.EvalSymlinks(filepath.Join(parent, "tmp"))
	if dir.Path() != resolved {
		t.Errorf("path %q, want the resolved %q", dir.Path(), resolved)
	}
	if info, err := os.Stat(dir.Path()); err != nil || info.Mode().Perm() != 0700 {
		t.Errorf("mode %v, %v; want 0700", info.Mode(), err)
	}
}

func TestRunCommandDeniesResolverSocket(t *testing.T) {
	runHelper(t, "unix", "/private/var/run/mDNSResponder")
}
