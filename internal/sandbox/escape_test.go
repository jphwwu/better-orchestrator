//go:build darwin

package sandbox

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// Only IP connections are needed by the provider. This listener has no service
// behind it and belongs to the test.
func TestEscapeRulesDenyUnixSocketConnections(t *testing.T) {
	if path := os.Getenv("BO_TEST_CONNECT_SOCKET"); path != "" {
		conn, err := net.Dial("unix", path)
		if conn != nil {
			conn.Close()
		}
		if !errors.Is(err, syscall.EPERM) {
			t.Fatalf("want EPERM, got %v", err)
		}
		return
	}

	// t.TempDir carries the test's long name; under macOS's default TMPDIR
	// the socket path would pass the 104-byte limit of a Unix socket address.
	dir, err := os.MkdirTemp("", "bo-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "local.sock")
	socket, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()

	profile := "(version 1)(allow default)" + EscapeRules()
	client := exec.Command(sandboxExecutable, "-p", profile, os.Args[0], "-test.run=^TestEscapeRulesDenyUnixSocketConnections$")
	client.Env = append(os.Environ(), "BO_TEST_CONNECT_SOCKET="+path)
	if out, err := client.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// Shortcuts runs a user's shortcut, which can hold a shell script, in its
// own services outside the sandbox. A sandboxed command must not reach them;
// listing the shortcuts uses the same services and has no side effects.
func TestEscapeRulesKeepShortcutsClosed(t *testing.T) {
	const shortcuts = "/usr/bin/shortcuts"
	if _, err := os.Stat(shortcuts); err != nil {
		t.Skip("no shortcuts command")
	}
	if output, err := exec.Command(shortcuts, "list").CombinedOutput(); err != nil {
		t.Skipf("shortcuts list fails outside the sandbox: %v %s", err, output)
	}

	profile := "(version 1)(allow default)" + EscapeRules()
	if output, err := exec.Command(sandboxExecutable, "-p", profile, shortcuts, "list").CombinedOutput(); err == nil {
		t.Fatalf("a sandboxed command reached the Shortcuts services:\n%s", output)
	}
}

// cfprefsd writes preferences outside the sandbox, so a sandboxed command
// could change another app's settings, such as a Terminal startup command.
// Reading preferences stays possible.
func TestEscapeRulesKeepPreferencesReadOnly(t *testing.T) {
	const domain = "invalid.better-orchestrator.escape-probe"
	t.Cleanup(func() { _ = exec.Command("/usr/bin/defaults", "delete", domain).Run() })

	// Like the writing profiles, the sandbox itself may not write files
	// outside the worktree; cfprefsd would write for it.
	profile := `(version 1)(allow default)(deny file-write*)(allow file-write* (literal "/dev/null"))` + EscapeRules()
	if output, err := exec.Command(sandboxExecutable, "-p", profile, "/usr/bin/defaults", "write", domain, "key", "value").CombinedOutput(); err == nil {
		t.Errorf("a sandboxed command wrote a preference domain:\n%s", output)
	}
	if output, err := exec.Command("/usr/bin/defaults", "read", domain, "key").CombinedOutput(); err == nil {
		t.Errorf("the preference was written: %s", output)
	}
	if output, err := exec.Command(sandboxExecutable, "-p", profile, "/usr/bin/defaults", "read", "-g").CombinedOutput(); err != nil {
		t.Errorf("reading preferences failed in the sandbox: %v %s", err, output)
	}
}

// An app the worker builds in its worktree and opens through LaunchServices
// would run outside the sandbox, started by launchd. EscapeRules stops that.
func TestEscapeRulesKeepLaunchServicesClosed(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "outside", "escaped")
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "work", "Probe.app")
	executable := filepath.Join(app, "Contents", "MacOS", "Probe")
	if err := os.MkdirAll(filepath.Dir(executable), 0700); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>Probe</string>
<key>CFBundleIdentifier</key><string>invalid.better-orchestrator.escape-probe</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>LSBackgroundOnly</key><true/>
</dict></plist>
`
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(plist), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister", "-u", app).Run()
	})

	profile := `(version 1)
(allow default)
(deny file-write*)
(allow file-write* (literal "/dev/null") (subpath "` + filepath.Join(root, "work") + `"))
` + EscapeRules()
	if output, err := exec.Command(sandboxExecutable, "-p", profile, "/usr/bin/true").CombinedOutput(); err != nil {
		t.Fatalf("the profile does not apply: %v %s", err, output)
	}
	_ = exec.Command(sandboxExecutable, "-p", profile, "/usr/bin/open", "-g", "-j", app).Run()

	time.Sleep(2 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("an app escaped the sandbox through LaunchServices")
	}
}

// Another process's arguments and environment can hold credentials; the
// orchestrator's environment, for one, holds the runtimes' API keys.
func TestEscapeRulesKeepOtherProcessesArgumentsClosed(t *testing.T) {
	sandboxtest.AssertArgumentsClosed(t, "(version 1)(allow default)"+EscapeRules())
}
