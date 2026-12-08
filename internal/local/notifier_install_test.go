package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBuildTools stands in for xcode-select, swiftc and codesign. Its swiftc
// writes a shell script instead of an executable, so the tests start a helper
// that records its arguments and reports like the real app, without building
// Swift or posting a notification.
type fakeBuildTools struct {
	directory string

	mu    sync.Mutex
	calls []string
	// helper is the body of the script swiftc writes. A helper that stays
	// alive must exec its sleep, or the sleep keeps the app's pipes open.
	helper string
	// failing makes the named tool fail, as a Mac without developer tools would.
	failing string
	// verifyFails makes the check of an installed app's signature fail.
	verifyFails bool
}

func newFakeBuildTools(t *testing.T) *fakeBuildTools {
	t.Helper()
	return &fakeBuildTools{directory: t.TempDir(), helper: "echo posted"}
}

func (f *fakeBuildTools) recordedArguments(t *testing.T) []string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(f.directory, "arguments"))
	if err != nil {
		t.Fatalf("the helper never ran: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
}

// count counts the calls of a tool; signature checks count as "verify".
func (f *fakeBuildTools) count(tool string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(f.calls), func(call string) bool { return call != tool }))
}

func (f *fakeBuildTools) run(_ context.Context, name string, args ...string) error {
	tool := filepath.Base(name)
	if tool == "codesign" && args[0] == "--verify" {
		tool = "verify"
	}

	f.mu.Lock()
	f.calls = append(f.calls, tool)
	failing, verifyFails, helper := f.failing, f.verifyFails, f.helper
	f.mu.Unlock()
	if tool == failing || (tool == "verify" && verifyFails) {
		return errors.New(tool + " failed: not found")
	}

	if tool == "swiftc" {
		output := args[slices.Index(args, "-o")+1]
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + filepath.Join(f.directory, "arguments") + "'\n" + helper + "\n"
		return os.WriteFile(output, []byte(script), 0755)
	}
	return nil
}

// newTestNotifierApp is a shared service's app in its own install directory.
func newTestNotifierApp(t *testing.T, tools *fakeBuildTools) *notifierApp {
	t.Helper()
	return newTestNotifierAppIn(t, tools, filepath.Join(t.TempDir(), "support"))
}

// newTestNotifierAppIn is an app that shares the install directory, as the
// services of different builds on one Mac do.
func newTestNotifierAppIn(t *testing.T, tools *fakeBuildTools, directory string) *notifierApp {
	t.Helper()
	app := &notifierApp{directory: directory, executable: "/opt/better orchestrator/bin/better-orchestrator", writesLauncher: true, run: tools.run}
	t.Cleanup(app.stopHelpers)
	return app
}

// stopHelpers ends the helpers a test left running.
func (a *notifierApp) stopHelpers() {
	a.posting.mu.Lock()
	defer a.posting.mu.Unlock()
	for _, process := range a.posting.helpers {
		_ = process.Kill()
	}
}

func installedBuildVersion(t *testing.T, app *notifierApp) string {
	t.Helper()
	plist, err := os.ReadFile(app.infoPlistPath())
	if err != nil {
		t.Fatal(err)
	}
	match := buildVersionPattern.FindSubmatch(plist)
	if match == nil {
		t.Fatalf("installed Info.plist has no build version: %s", plist)
	}
	return string(match[2])
}

func TestNotifierAppIsBuiltOnFirstNeedAndReused(t *testing.T) {
	tools := newFakeBuildTools(t)
	app := newTestNotifierApp(t, tools)
	if _, err := os.Stat(app.directory); !os.IsNotExist(err) {
		t.Fatal("the app exists before any notification needed it")
	}

	notification := Notification{Title: "Better Orchestrator", Body: "Rock in shared needs approval.", HostApp: "com.anthropic.claudefordesktop", TUIOpen: true}
	for range 2 {
		if err := app.post(t.Context(), notification); err != nil {
			t.Fatal(err)
		}
	}

	if tools.count("swiftc") != 1 || tools.count("codesign") != 1 || tools.count("verify") != 1 {
		t.Fatalf("tool calls = %v, want one build and one signature, and a check of the signature before reusing the app", tools.calls)
	}
	want := []string{"--title", "Better Orchestrator", "--body", "Rock in shared needs approval.", "--activate", "com.anthropic.claudefordesktop"}
	if got := tools.recordedArguments(t); !slices.Equal(got, want) {
		t.Fatalf("helper arguments = %q, want %q", got, want)
	}

	if _, err := os.Stat(app.executablePath()); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(app.directory); len(entries) != 2 {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Fatalf("install directory holds %v, want only the app and its lock file", names)
	}
}

func TestNotifierAppTakesTheTestBundleIDAndVersion(t *testing.T) {
	tools := newFakeBuildTools(t)
	app := newTestNotifierApp(t, tools)
	app.bundleID, app.version = "test.better-orchestrator.notifier", 7
	if _, err := app.ensureInstalled(t.Context()); err != nil {
		t.Fatal(err)
	}

	plist, err := os.ReadFile(app.infoPlistPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plist), "<string>test.better-orchestrator.notifier</string>") || strings.Contains(string(plist), notifierBundleID) {
		t.Fatalf("Info.plist = %s, want the test bundle ID only", plist)
	}
	if got := installedBuildVersion(t, app); got != "7" {
		t.Fatalf("installed build version = %s, want 7", got)
	}
}

// Services of different builds share one installed app: the shared service
// and private MCP sessions started from other checkouts.
func TestNotifierAppIsReplacedOnlyByAHigherBuildVersion(t *testing.T) {
	tools := newFakeBuildTools(t)
	directory := filepath.Join(t.TempDir(), "support")
	older := newTestNotifierAppIn(t, tools, directory)
	older.version = 1
	newer := newTestNotifierAppIn(t, tools, directory)
	newer.version = 2
	notification := Notification{Title: "T", Body: "B", TUIOpen: true}

	if err := older.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}
	if err := newer.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}
	if tools.count("swiftc") != 2 || installedBuildVersion(t, newer) != "2" {
		t.Fatalf("calls = %v, version %s; want the newer build to replace the older one", tools.calls, installedBuildVersion(t, newer))
	}

	// The older build never takes the app back, however often it posts.
	for range 3 {
		if err := older.post(t.Context(), notification); err != nil {
			t.Fatal(err)
		}
		if err := newer.post(t.Context(), notification); err != nil {
			t.Fatal(err)
		}
	}
	if tools.count("swiftc") != 2 || installedBuildVersion(t, older) != "2" {
		t.Fatalf("calls = %v, version %s; want no further build", tools.calls, installedBuildVersion(t, older))
	}
}

func TestNotifierAppIsBuiltAgainWhenItsSignatureIsBroken(t *testing.T) {
	tools := newFakeBuildTools(t)
	app := newTestNotifierApp(t, tools)
	notification := Notification{Title: "T", Body: "B", TUIOpen: true}
	if err := app.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}

	tools.mu.Lock()
	tools.verifyFails = true
	tools.mu.Unlock()
	if err := app.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}
	if tools.count("swiftc") != 2 {
		t.Fatalf("calls = %v, want a second build for the broken signature", tools.calls)
	}
}

func TestNotifierAppIsBuiltAgainWhenItsExecutableIsMissing(t *testing.T) {
	tools := newFakeBuildTools(t)
	app := newTestNotifierApp(t, tools)
	notification := Notification{Title: "T", Body: "B", TUIOpen: true}
	if err := app.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(app.executablePath()); err != nil {
		t.Fatal(err)
	}

	if err := app.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}
	if tools.count("swiftc") != 2 {
		t.Fatalf("calls = %v, want a second build for the missing executable", tools.calls)
	}
}

func TestAnOlderAppThatWorksBeatsAFailedBuild(t *testing.T) {
	tools := newFakeBuildTools(t)
	directory := filepath.Join(t.TempDir(), "support")
	older := newTestNotifierAppIn(t, tools, directory)
	older.version = 1
	if _, err := older.ensureInstalled(t.Context()); err != nil {
		t.Fatal(err)
	}

	newer := newTestNotifierAppIn(t, tools, directory)
	newer.version = 2
	tools.mu.Lock()
	tools.failing = "swiftc"
	tools.mu.Unlock()
	if err := newer.post(t.Context(), Notification{Title: "T", Body: "B", TUIOpen: true}); err != nil {
		t.Fatalf("the older app still posts: %v", err)
	}
}

func TestStaleStagingDirectoriesAreSweptBeforeABuild(t *testing.T) {
	tools := newFakeBuildTools(t)
	app := newTestNotifierApp(t, tools)
	if err := os.MkdirAll(app.directory, 0700); err != nil {
		t.Fatal(err)
	}
	old, recent := filepath.Join(app.directory, ".build-crashed"), filepath.Join(app.directory, ".build-running")
	for _, directory := range []string{old, recent} {
		if err := os.MkdirAll(filepath.Join(directory, "Better Orchestrator.app"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	longAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	if _, err := app.ensureInstalled(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("a staging directory from a crashed build, an hour old, was left behind")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatal("a recent staging directory, perhaps another service's running build, was removed")
	}
}

func TestLauncherIsWrittenByTheSharedServiceOnly(t *testing.T) {
	tools := newFakeBuildTools(t)
	directory := filepath.Join(t.TempDir(), "support")
	shared := newTestNotifierAppIn(t, tools, directory)
	private := newTestNotifierAppIn(t, tools, directory)
	private.writesLauncher = false
	private.executable = "/elsewhere/checkout/bin/better-orchestrator"
	launcher := filepath.Join(directory, launcherName)

	// A private session that finds no launcher gives the click no target.
	if args := private.arguments(Notification{Title: "T", Body: "B"}); slices.Contains(args, "--open-tui") {
		t.Fatalf("a private session wrote or used a launcher that does not exist: %q", args)
	}
	if _, err := os.Stat(launcher); err == nil {
		t.Fatal("a private session wrote the launcher")
	}

	want := "#!/bin/zsh\nexec '/opt/better orchestrator/bin/better-orchestrator' tui\n"
	if args := shared.arguments(Notification{Title: "T", Body: "B"}); !slices.Equal(args[4:], []string{"--open-tui", launcher}) {
		t.Fatalf("shared service arguments = %q", args)
	}
	for range 3 {
		if args := private.arguments(Notification{Title: "T", Body: "B"}); !slices.Equal(args[4:], []string{"--open-tui", launcher}) {
			t.Fatalf("a private session did not use the shared launcher: %q", args)
		}
		if script, _ := os.ReadFile(launcher); string(script) != want {
			t.Fatalf("launcher = %q, want it to keep running the shared service's binary", script)
		}
	}
	if info, _ := os.Stat(launcher); info.Mode().Perm() != 0700 {
		t.Fatalf("launcher mode = %v, want 0700", info.Mode().Perm())
	}
}

func TestLauncherWithoutTheExecBitIsRepaired(t *testing.T) {
	tools := newFakeBuildTools(t)
	shared := newTestNotifierApp(t, tools)
	launcher := filepath.Join(shared.directory, launcherName)
	if err := os.MkdirAll(shared.directory, 0700); err != nil {
		t.Fatal(err)
	}
	// The right content without the exec bit: Terminal.app would not run it.
	script := "#!/bin/zsh\nexec '/opt/better orchestrator/bin/better-orchestrator' tui\n"
	if err := os.WriteFile(launcher, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}

	if args := shared.arguments(Notification{Title: "T", Body: "B"}); !slices.Contains(args, "--open-tui") {
		t.Fatalf("arguments = %q, want the repaired launcher", args)
	}
	if info, _ := os.Stat(launcher); info.Mode().Perm() != 0700 {
		t.Fatalf("launcher mode = %v, want 0700", info.Mode().Perm())
	}

	private := newTestNotifierAppIn(t, tools, shared.directory)
	private.writesLauncher = false
	if err := os.Chmod(launcher, 0600); err != nil {
		t.Fatal(err)
	}
	if args := private.arguments(Notification{Title: "T", Body: "B"}); slices.Contains(args, "--open-tui") {
		t.Fatalf("a private session used a launcher that cannot run: %q", args)
	}
}

// The recorded hash keeps a change to the app's source from shipping without a
// new build version: services rebuild the installed app only for a higher one.
func TestNotifierBuildVersionCoversItsSource(t *testing.T) {
	const recordedVersion = 1
	const recordedHash = "4302357dc43d8c82c6695c90e521c96e87230fc95b0c3410adf83fcaf6007dd0"

	version, err := embeddedBuildVersion()
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	for _, name := range []string{"notifier/main.swift", "notifier/Info.plist", "notifier/AppIcon.icns"} {
		content, err := notifierSource.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		hash.Write([]byte(name))
		hash.Write(content)
	}
	got := hex.EncodeToString(hash.Sum(nil))

	if version != recordedVersion || got != recordedHash {
		t.Fatalf("the notifier source changed (version %d, hash %s): raise CFBundleVersion in internal/local/notifier/Info.plist, then record the new version and hash in this test", version, got)
	}
}
