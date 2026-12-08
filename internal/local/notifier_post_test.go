package local

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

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
				launcher := filepath.Join(app.directory, launcherName)
				if len(got) != 2 || got[0] != "--open-tui" || got[1] != launcher {
					t.Fatalf("click target = %q, want --open-tui %s", got, launcher)
				}
				script, err := os.ReadFile(launcher)
				if err != nil || string(script) != "#!/bin/zsh\nexec '/opt/better orchestrator/bin/better-orchestrator' tui\n" {
					t.Fatalf("launcher = %q, %v", script, err)
				}
				return
			}
			if !slices.Equal(got, test.want) && (len(got) != 0 || len(test.want) != 0) {
				t.Fatalf("click target = %q, want %q", got, test.want)
			}
			if _, err := os.Stat(filepath.Join(app.directory, launcherName)); err == nil {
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

// testClock is a clock the tests move by hand.
type testClock struct {
	mu      sync.Mutex
	current time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *testClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = c.current.Add(by)
}

type recordedFallbacks struct {
	mu    sync.Mutex
	shown []string
}

func (r *recordedFallbacks) show(_ context.Context, title, body string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shown = append(r.shown, title+" / "+body)
	return nil
}

func (r *recordedFallbacks) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.shown)
}

func newTestMacNotifier(app *notifierApp, fallbacks *recordedFallbacks) *macNotifier {
	return &macNotifier{app: app, fallback: fallbacks.show, now: time.Now}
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
			fallbacks := &recordedFallbacks{}
			notifier := newTestMacNotifier(newTestNotifierApp(t, tools), fallbacks)

			for range 2 {
				if err := notifier.display(t.Context(), Notification{Title: "Better Orchestrator", Body: "Rock in shared needs approval."}); err != nil {
					t.Fatal(err)
				}
			}

			if fallbacks.count() != 2 || fallbacks.shown[0] != "Better Orchestrator / Rock in shared needs approval." {
				t.Fatalf("osascript notifications = %q, want both shown through osascript", fallbacks.shown)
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
	notifier := newTestMacNotifier(newTestNotifierApp(t, tools), &recordedFallbacks{})

	for range 3 {
		_ = notifier.display(t.Context(), Notification{Title: "T", Body: "B"})
	}
	if tools.count("swiftc") != 1 {
		t.Fatalf("tool calls = %v, want one build attempt until the service restarts", tools.calls)
	}
}

func TestMacNotifierUsesTheAppWhenItWorks(t *testing.T) {
	tools := newFakeBuildTools(t)
	fallbacks := &recordedFallbacks{}
	notifier := newTestMacNotifier(newTestNotifierApp(t, tools), fallbacks)
	if err := notifier.display(t.Context(), Notification{Title: "T", Body: "B", TUIOpen: true}); err != nil {
		t.Fatal(err)
	}
	if fallbacks.count() != 0 {
		t.Fatalf("osascript notifications = %q, want none although the app posted", fallbacks.shown)
	}
}

// The user denies the permission after a minute: the event is long over, and
// a Script Editor notification now would only confuse.
func TestMacNotifierDropsAStaleNotificationInsteadOfAFallbackNobodyWants(t *testing.T) {
	output := captureLog(t)
	tools := newFakeBuildTools(t)
	tools.helper = "echo denied >&2\nexit 3"
	fallbacks := &recordedFallbacks{}
	notifier := newTestMacNotifier(newTestNotifierApp(t, tools), fallbacks)
	created := time.Now().Add(-time.Minute)

	for range 3 {
		if err := notifier.display(t.Context(), Notification{Title: "T", Body: "B", Created: created}); err != nil {
			t.Fatal(err)
		}
	}
	// A fresh event after the denial still reaches the owner through the fallback.
	if err := notifier.display(t.Context(), Notification{Title: "T", Body: "fresh", Created: time.Now()}); err != nil {
		t.Fatal(err)
	}

	if fallbacks.count() != 1 || !strings.HasSuffix(fallbacks.shown[0], "fresh") {
		t.Fatalf("osascript notifications = %q, want only the fresh one", fallbacks.shown)
	}
	if strings.Count(output.String(), "Dropping a notification") != 1 {
		t.Fatalf("log = %q, want one line about the dropped notifications", output.String())
	}
}

func TestAnUnansweredPermissionPromptEndsOnceAndPausesTheApp(t *testing.T) {
	captureLog(t)
	tools := newFakeBuildTools(t)
	starts := filepath.Join(tools.directory, "starts")
	// The app waits for the prompt and never reports.
	tools.helper = "echo started >> '" + starts + "'\nexec sleep 30"
	app := newTestNotifierApp(t, tools)
	app.postTimeout = time.Second
	clock := &testClock{current: time.Now()}
	app.now = clock.now
	fallbacks := &recordedFallbacks{}
	notifier := newTestMacNotifier(app, fallbacks)
	notifier.now = clock.now

	// The first event waits out the prompt, so by the time the fallback would
	// fire it is minutes old and is dropped.
	first := Notification{Title: "T", Body: "first", Created: clock.now().Add(-2 * time.Minute)}
	if err := notifier.display(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if fallbacks.count() != 0 {
		t.Fatalf("osascript notifications = %q, want the late duplicate dropped", fallbacks.shown)
	}

	// Within the pause no app starts: a fresh event goes to the fallback at once.
	for range 3 {
		if err := notifier.display(t.Context(), Notification{Title: "T", Body: "fresh", Created: clock.now()}); err != nil {
			t.Fatal(err)
		}
	}
	if fallbacks.count() != 3 {
		t.Fatalf("osascript notifications = %q, want three fresh ones", fallbacks.shown)
	}
	if content, _ := os.ReadFile(starts); strings.Count(string(content), "started") != 1 {
		t.Fatalf("the app started %q times, want once for the unanswered prompt", content)
	}

	// After the pause the app is asked again.
	clock.advance(promptUnansweredPause + time.Second)
	_ = notifier.display(t.Context(), Notification{Title: "T", Body: "later", Created: clock.now()})
	if content, _ := os.ReadFile(starts); strings.Count(string(content), "started") != 2 {
		t.Fatalf("the app started %q times, want a second start after the pause", content)
	}
}

// During the first prompt, a burst of events must wait behind it instead of
// starting an app each.
func TestNotificationsWaitForEachOtherToBePosted(t *testing.T) {
	tools := newFakeBuildTools(t)
	record := filepath.Join(tools.directory, "sequence")
	tools.helper = "echo start >> '" + record + "'\nsleep 0.1\necho posted >> '" + record + "'\necho posted"
	app := newTestNotifierApp(t, tools)

	var wait sync.WaitGroup
	for range 5 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if err := app.post(t.Context(), Notification{Title: "T", Body: "B", TUIOpen: true}); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()

	content, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for range 5 {
		want = append(want, "start", "posted")
	}
	if got := strings.Fields(string(content)); !slices.Equal(got, want) {
		t.Fatalf("helper events = %q, want one app at a time", got)
	}
}

func TestAtMostAFewHelpersWaitForAClick(t *testing.T) {
	tools := newFakeBuildTools(t)
	tools.helper = "echo posted\nexec sleep 30"
	app := newTestNotifierApp(t, tools)
	app.maxHelpers = 2

	for range 5 {
		if err := app.post(t.Context(), Notification{Title: "T", Body: "B", TUIOpen: true}); err != nil {
			t.Fatal(err)
		}
	}

	app.posting.mu.Lock()
	running := len(app.posting.helpers)
	app.posting.mu.Unlock()
	if running != 2 {
		t.Fatalf("%d helpers wait for a click, want the cap of 2", running)
	}
}
