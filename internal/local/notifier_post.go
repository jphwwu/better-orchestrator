package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// notifierPostTimeout bounds the wait for the system to take a
	// notification. The first notification waits for the user's answer to the
	// permission prompt.
	notifierPostTimeout = 2 * time.Minute
	// promptUnansweredPause is how long the service leaves the app alone after
	// a permission prompt stayed unanswered. Notifications in that time go
	// straight to the fallback instead of asking again.
	promptUnansweredPause = 10 * time.Minute
	// maxNotifierHelpers caps the app processes that wait for a click. A new
	// one beyond the cap ends the oldest, whose notification stays in the
	// Notification Center and starts the app again on a click.
	maxNotifierHelpers = 8
	// notifierStderrLimit is how much of the app's stderr a failure keeps.
	notifierStderrLimit = 1024
	// staleNotificationAge is how old a notification may be when its fallback
	// would fire. An older one is dropped: the user has seen the worker's
	// state change elsewhere, or answered the permission prompt late.
	staleNotificationAge = 10 * time.Second
	// fallbackTimeout bounds one osascript notification.
	fallbackTimeout = 5 * time.Second

	// Exit codes of the app, see notifier/main.swift.
	notifierExitNotAllowed = 3
)

var (
	errNotifierNotAllowed = errors.New("notifications are not allowed for the notifier app")
	errPromptUnanswered   = errors.New("the permission prompt of the notifier app is unanswered")
)

// Notification is one desktop notification the service shows itself.
type Notification struct {
	Title string
	Body  string
	// Created is when the service learned of the event; zero counts as now.
	Created time.Time
	// HostApp is the bundle ID of the app that hosts the connected TUI, empty
	// when it is unknown. A click brings it to the front.
	HostApp string
	// TUIOpen is set when a TUI is connected. With no TUI open and no host
	// app, a click opens the TUI in Terminal.app.
	TUIOpen bool
}

// posting is the state of the notifications in flight.
type posting struct {
	// gate lets one notification at a time wait for the system to take it. The
	// first notification waits for the permission prompt, and the ones that
	// come in that time wait behind it instead of starting an app each.
	gate sync.Mutex
	// pausedUntil is set after an unanswered prompt.
	pausedUntil time.Time

	mu sync.Mutex
	// helpers are the app processes that wait for a click, the oldest first.
	helpers []*os.Process
}

// post shows the notification through the app, which builds first when it must.
// It returns once the system took the notification. The app then keeps running
// until the user clicks it or its own timeout ends.
func (a *notifierApp) post(ctx context.Context, notification Notification) error {
	a.posting.gate.Lock()
	defer a.posting.gate.Unlock()

	if a.clock().Before(a.posting.pausedUntil) {
		return errPromptUnanswered
	}
	executable, err := a.ensureInstalled(ctx)
	if err != nil {
		return err
	}

	err = a.startNotifier(ctx, executable, a.arguments(notification))
	if errors.Is(err, errPromptUnanswered) {
		a.posting.pausedUntil = a.clock().Add(promptUnansweredPause)
	}
	return err
}

// arguments are the command line that posts a notification and sets where a
// click leads: the host app of the TUI, or without a TUI, Terminal.app with
// the TUI.
func (a *notifierApp) arguments(notification Notification) []string {
	args := []string{"--title", notification.Title, "--body", notification.Body}
	switch {
	case notification.HostApp != "":
		args = append(args, "--activate", notification.HostApp)
	case !notification.TUIOpen:
		if launcher, ok := a.launcher(); ok {
			args = append(args, "--open-tui", launcher)
		}
	}
	return args
}

// startNotifier starts the app and waits until it reports that the system took
// the notification. The process keeps running afterwards, to route the click,
// so it is not tied to ctx: only a failure before the report ends it.
func (a *notifierApp) startNotifier(ctx context.Context, executable string, args []string) error {
	posted := make(chan struct{})
	var stderr bytes.Buffer
	process := exec.Command(executable, args...)
	process.Stdout = &postedSignal{posted: posted}
	process.Stderr = &limitedWriter{buffer: &stderr}
	if err := process.Start(); err != nil {
		return err
	}
	a.track(process.Process)

	exited := make(chan error, 1)
	go func() {
		err := process.Wait()
		a.untrack(process.Process)
		exited <- err
	}()

	timeout := a.postTimeout
	if timeout == 0 {
		timeout = notifierPostTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-posted:
		return nil
	case err := <-exited:
		select {
		case <-posted:
			return nil
		default:
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == notifierExitNotAllowed {
			return fmt.Errorf("%w: %s", errNotifierNotAllowed, strings.TrimSpace(stderr.String()))
		}
		if err == nil {
			return errors.New("notifier app ended without posting the notification")
		}
		return fmt.Errorf("notifier app: %w: %s", err, strings.TrimSpace(stderr.String()))
	case <-timer.C:
		_ = process.Process.Kill()
		return errPromptUnanswered
	case <-ctx.Done():
		_ = process.Process.Kill()
		return ctx.Err()
	}
}

// track remembers a running app process, and ends the oldest ones beyond the cap.
func (a *notifierApp) track(process *os.Process) {
	limit := a.maxHelpers
	if limit == 0 {
		limit = maxNotifierHelpers
	}

	a.posting.mu.Lock()
	defer a.posting.mu.Unlock()
	for len(a.posting.helpers) >= limit {
		_ = a.posting.helpers[0].Kill()
		a.posting.helpers = a.posting.helpers[1:]
	}
	a.posting.helpers = append(a.posting.helpers, process)
}

func (a *notifierApp) untrack(process *os.Process) {
	a.posting.mu.Lock()
	defer a.posting.mu.Unlock()
	a.posting.helpers = slices.DeleteFunc(a.posting.helpers, func(other *os.Process) bool { return other == process })
}

// postedSignal closes posted when the app reports that the system took the
// notification.
type postedSignal struct {
	once   sync.Once
	posted chan struct{}
}

func (s *postedSignal) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("posted")) {
		s.once.Do(func() { close(s.posted) })
	}
	return len(data), nil
}

// limitedWriter keeps the first notifierStderrLimit bytes of what the app says
// on stderr.
type limitedWriter struct{ buffer *bytes.Buffer }

func (w *limitedWriter) Write(data []byte) (int, error) {
	if room := notifierStderrLimit - w.buffer.Len(); room > 0 {
		w.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}

// macNotifier shows notifications through Better Orchestrator.app and falls
// back to osascript when the app is unavailable.
type macNotifier struct {
	app      *notifierApp
	fallback func(ctx context.Context, title, body string) error
	now      func() time.Time

	reportFallback sync.Once
	reportStale    sync.Once
}

// newMacNotifier shows the notifications of the shared service, or of a
// private session when shared is false.
func newMacNotifier(shared bool) *macNotifier {
	app, err := newNotifierApp(shared)
	if err != nil {
		log.Printf("Better Orchestrator.app is unavailable, notifications use osascript: %v", err)
	}
	return &macNotifier{app: app, fallback: displayOsascriptNotification, now: time.Now}
}

// display shows the notification. It falls back to osascript when the app
// cannot be built or started, the Mac has no Swift toolchain, or the user did
// not allow its notifications, and logs why once. A notification that is
// stale by the time the fallback would fire is dropped instead, so an
// unanswered permission prompt does not produce a late second notification.
func (n *macNotifier) display(ctx context.Context, notification Notification) error {
	var err error
	if n.app == nil {
		err = errors.New("no install directory")
	} else if err = n.app.post(ctx, notification); err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	n.reportFallback.Do(func() {
		log.Printf("Better Orchestrator.app cannot show notifications, using osascript instead (its sender is Script Editor): %v", err)
	})
	if age := n.now().Sub(notification.Created); !notification.Created.IsZero() && age > staleNotificationAge {
		n.reportStale.Do(func() {
			log.Printf("Dropping a notification that is %s old: the fallback came too late to be of use", age.Round(time.Second))
		})
		return nil
	}

	fallbackContext, cancel := context.WithTimeout(ctx, fallbackTimeout)
	defer cancel()
	return n.fallback(fallbackContext, notification.Title, notification.Body)
}
