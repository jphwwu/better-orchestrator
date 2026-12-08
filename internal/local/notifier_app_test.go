package local

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeBuildTools stands in for xcode-select, swiftc and codesign. Its swiftc
// writes a shell script instead of an executable, so the tests start a helper
// that records its arguments and reports like the real app, without building
// Swift or posting a notification.
type fakeBuildTools struct {
	directory string
	calls     []string
	// helper is the body of the script swiftc writes.
	helper string
	// failing makes the named tool fail, as a Mac without developer tools would.
	failing string
}

func newFakeBuildTools(t *testing.T) *fakeBuildTools {
	t.Helper()
	directory := t.TempDir()
	return &fakeBuildTools{directory: directory, helper: "echo posted"}
}

func (f *fakeBuildTools) recordedArguments(t *testing.T) []string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(f.directory, "arguments"))
	if err != nil {
		t.Fatalf("the helper never ran: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
}

func (f *fakeBuildTools) count(tool string) int {
	return len(slices.DeleteFunc(slices.Clone(f.calls), func(call string) bool { return call != tool }))
}

func (f *fakeBuildTools) run(_ context.Context, name string, args ...string) error {
	tool := filepath.Base(name)
	f.calls = append(f.calls, tool)
	if tool == f.failing {
		return errors.New(tool + " failed: not found")
	}

	if tool == "swiftc" {
		output := args[slices.Index(args, "-o")+1]
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + filepath.Join(f.directory, "arguments") + "'\n" + f.helper + "\n"
		return os.WriteFile(output, []byte(script), 0755)
	}
	return nil
}

func newTestNotifierApp(t *testing.T, tools *fakeBuildTools) *notifierApp {
	t.Helper()
	return &notifierApp{directory: filepath.Join(t.TempDir(), "support"), executable: "/opt/better orchestrator/bin/better-orchestrator", run: tools.run}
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

	if tools.count("swiftc") != 1 || tools.count("codesign") != 1 {
		t.Fatalf("tool calls = %v, want one build and one signature for two notifications", tools.calls)
	}
	want := []string{"--title", "Better Orchestrator", "--body", "Rock in shared needs approval.", "--activate", "com.anthropic.claudefordesktop"}
	if got := tools.recordedArguments(t); !slices.Equal(got, want) {
		t.Fatalf("helper arguments = %q, want %q", got, want)
	}

	if _, err := os.Stat(filepath.Join(app.directory, notifierAppName, "Contents", "MacOS", notifierExecutable)); err != nil {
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

func TestNotifierAppIsBuiltAgainWhenItsSourceChanges(t *testing.T) {
	tools := newFakeBuildTools(t)
	app := newTestNotifierApp(t, tools)
	notification := Notification{Title: "T", Body: "B", TUIOpen: true}
	if err := app.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}

	// An app built from older source carries another hash.
	hashFile := filepath.Join(app.appPath(), "Contents", "Resources", notifierHashFile)
	if err := os.WriteFile(hashFile, []byte("hash of the old source"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := app.post(t.Context(), notification); err != nil {
		t.Fatal(err)
	}

	if tools.count("swiftc") != 2 {
		t.Fatalf("tool calls = %v, want a second build for the changed source", tools.calls)
	}
	hash, err := sourceHash()
	if err != nil {
		t.Fatal(err)
	}
	if installed, _ := os.ReadFile(hashFile); string(installed) != hash {
		t.Fatalf("installed hash = %q, want %q", installed, hash)
	}
}

func TestNotifierAppClickTargets(t *testing.T) {
	tests := []struct {
		name         string
		notification Notification
		want         []string
		launcher     bool
	}{
		{"Claude desktop terminal", Notification{HostApp: "com.anthropic.claudefordesktop", TUIOpen: true}, []string{"--activate", "com.anthropic.claudefordesktop"}, false},
		{"Terminal.app", Notification{HostApp: "com.apple.Terminal", TUIOpen: true}, []string{"--activate", "com.apple.Terminal"}, false},
		{"TUI open, host unknown", Notification{TUIOpen: true}, nil, false},
		{"no TUI open", Notification{}, []string{"--open-tui"}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tools := newFakeBuildTools(t)
			app := newTestNotifierApp(t, tools)
			test.notification.Title, test.notification.Body = "Better Orchestrator", "Rock in shared needs approval."
			if err := app.post(t.Context(), test.notification); err != nil {
				t.Fatal(err)
			}

			got := tools.recordedArguments(t)[4:]
			if test.launcher {
				launcher := filepath.Join(app.directory, "open-tui.command")
				if len(got) != 2 || got[0] != "--open-tui" || got[1] != launcher {
					t.Fatalf("click target = %q, want --open-tui %s", got, launcher)
				}
				script, err := os.ReadFile(launcher)
				if err != nil || string(script) != "#!/bin/zsh\nexec '/opt/better orchestrator/bin/better-orchestrator' tui\n" {
					t.Fatalf("launcher = %q, %v", script, err)
				}
				if info, _ := os.Stat(launcher); info.Mode().Perm() != 0700 {
					t.Fatalf("launcher mode = %v, want 0700", info.Mode().Perm())
				}
				return
			}
			if !slices.Equal(got, test.want) && !(len(got) == 0 && len(test.want) == 0) {
				t.Fatalf("click target = %q, want %q", got, test.want)
			}
			if _, err := os.Stat(filepath.Join(app.directory, "open-tui.command")); err == nil {
				t.Fatal("a launcher exists although the click goes to the host app")
			}
		})
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(writer) })
	return &output
}

func TestMacNotifierFallsBackToOsascriptWhenTheAppCannotRun(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*fakeBuildTools)
		logged  string
	}{
		{"no Swift toolchain", func(tools *fakeBuildTools) { tools.failing = "xcode-select" }, "no Swift toolchain"},
		{"build fails", func(tools *fakeBuildTools) { tools.failing = "swiftc" }, "build Better Orchestrator.app"},
		{"signing fails", func(tools *fakeBuildTools) { tools.failing = "codesign" }, "sign Better Orchestrator.app"},
		{"permission denied", func(tools *fakeBuildTools) {
			tools.helper = "echo 'notifications are turned off for Better Orchestrator in System Settings' >&2\nexit 3"
		}, "not allowed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := captureLog(t)
			tools := newFakeBuildTools(t)
			test.prepare(tools)
			var fallbacks []string
			notifier := &macNotifier{app: newTestNotifierApp(t, tools), fallback: func(_ context.Context, title, body string) error {
				fallbacks = append(fallbacks, title+" / "+body)
				return nil
			}}

			for range 2 {
				if err := notifier.display(t.Context(), Notification{Title: "Better Orchestrator", Body: "Rock in shared needs approval."}); err != nil {
					t.Fatal(err)
				}
			}

			if len(fallbacks) != 2 || fallbacks[0] != "Better Orchestrator / Rock in shared needs approval." {
				t.Fatalf("osascript notifications = %q, want both shown through osascript", fallbacks)
			}
			if count := strings.Count(output.String(), "using osascript"); count != 1 || !strings.Contains(output.String(), test.logged) {
				t.Fatalf("log = %q, want one line that names %q", output.String(), test.logged)
			}
		})
	}
}

func TestMacNotifierDoesNotRebuildAfterAFailedBuild(t *testing.T) {
	captureLog(t)
	tools := newFakeBuildTools(t)
	tools.failing = "swiftc"
	notifier := &macNotifier{app: newTestNotifierApp(t, tools), fallback: func(context.Context, string, string) error { return nil }}

	for range 3 {
		_ = notifier.display(t.Context(), Notification{Title: "T", Body: "B"})
	}
	if tools.count("swiftc") != 1 {
		t.Fatalf("tool calls = %v, want one build attempt until the service restarts", tools.calls)
	}
}

func TestMacNotifierUsesTheAppWhenItWorks(t *testing.T) {
	tools := newFakeBuildTools(t)
	notifier := &macNotifier{app: newTestNotifierApp(t, tools), fallback: func(context.Context, string, string) error {
		t.Fatal("osascript notification although the app posted")
		return nil
	}}
	if err := notifier.display(t.Context(), Notification{Title: "T", Body: "B", TUIOpen: true}); err != nil {
		t.Fatal(err)
	}
}
